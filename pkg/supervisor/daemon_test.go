package supervisor

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zph/mup/pkg/topology"
)

// handlerRoundTripper adapts an http.Handler directly to http.RoundTripper so
// ControlClient <-> NewControlHandler tests run without binding any OS sockets.
type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

// LOCAL-054: INI parser handles [supervisord], [inet_http_server], [include],
// relative globs, [program:*] with line continuations & env, and [group:*].
func TestParseConfig(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "mongod-30000"), 0755))

	nodeCfg := `[program:mongod-30000]
command = /usr/bin/env sh -c "echo hi" \
  --extra-arg
directory = /tmp
autostart = false
autorestart = unexpected
startsecs = 1
startretries = 2
stopwaitsecs = 15
stopsignal = INT
stdout_logfile = /tmp/out.log
stderr_logfile = /tmp/out.log
stdout_logfile_maxbytes = 10MB
stdout_logfile_backups = 4
environment = HOME="/home/tester",USER="tester"
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mongod-30000", "supervisor.conf"), []byte(nodeCfg), 0644))

	monCfg := `[program:vm]
command = /bin/sleep 10
stopsignal = TERM

[group:monitoring]
programs = vm
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "monitoring-supervisor.ini"), []byte(monCfg), 0644))

	mainCfg := `[supervisord]
logfile = /tmp/sup.log
pidfile = /tmp/sup.pid
identifier = demo

[inet_http_server]
port = 127.0.0.1:19123

[include]
files = mongod-30000/supervisor.conf monitoring-supervisor.ini
`
	mainPath := filepath.Join(dir, "supervisor.ini")
	require.NoError(t, os.WriteFile(mainPath, []byte(mainCfg), 0644))

	cfg, err := ParseConfigFile(mainPath)
	require.NoError(t, err)

	assert.Equal(t, "/tmp/sup.log", cfg.LogFile)
	assert.Equal(t, "/tmp/sup.pid", cfg.PIDFile)
	assert.Equal(t, "demo", cfg.Identifier)
	assert.Equal(t, "127.0.0.1:19123", cfg.HTTPAddr)
	assert.Equal(t, []string{"vm"}, cfg.Groups["monitoring"])

	prog := cfg.Programs["mongod-30000"]
	require.NotNil(t, prog)
	assert.Equal(t, []string{"/usr/bin/env", "sh", "-c", "echo hi", "--extra-arg"}, prog.Args)
	assert.Equal(t, "/tmp", prog.Directory)
	assert.False(t, prog.AutoStart)
	assert.Equal(t, "unexpected", prog.AutoRestart)
	assert.Equal(t, time.Second, prog.StartGrace)
	assert.Equal(t, 2, prog.StartRetries)
	assert.Equal(t, 15*time.Second, prog.StopWait)
	assert.Equal(t, syscall.SIGINT, prog.StopSignal)
	assert.Equal(t, int64(10*1024*1024), prog.LogMaxBytes)
	assert.Equal(t, 4, prog.LogBackups)
	assert.Equal(t, "/home/tester", prog.Environment["HOME"])
	assert.Equal(t, "tester", prog.Environment["USER"])
}

// LOCAL-055: embedded daemon supervises child lifecycles concurrently,
// handles groups, live reload, unexpected-exit autorestart, and clean shutdown.
func TestDaemon_Lifecycle(t *testing.T) {
	dir := t.TempDir()
	logA := filepath.Join(dir, "a.log")
	logB := filepath.Join(dir, "b.log")
	cfgPath := filepath.Join(dir, "supervisor.ini")

	ini := `[supervisord]
pidfile = ` + filepath.Join(dir, "supervisor.pid") + `

[program:p1]
command = /bin/sh -c "echo p1-started; sleep 30"
autostart = false
autorestart = unexpected
stopwaitsecs = 2
stopsignal = TERM
stdout_logfile = ` + logA + `
stderr_logfile = ` + logA + `

[program:p2]
command = /bin/sh -c "echo p2-started; sleep 30"
autostart = false
autorestart = unexpected
stopwaitsecs = 2
stopsignal = TERM
stdout_logfile = ` + logB + `
stderr_logfile = ` + logB + `

[program:crasher]
command = /bin/sh -c "exit 1"
autostart = false
autorestart = unexpected
startsecs = 5
startretries = 1

[group:workers]
programs = p1,p2
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(ini), 0644))

	d, err := NewDaemon(cfgPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Shutdown() })

	// Start group concurrently and verify it completes quickly (no 5s startsecs).
	start := time.Now()
	require.NoError(t, d.StartTargets([]string{"workers:*"}))
	assert.Less(t, time.Since(start), 2*time.Second)

	statuses, err := d.Status([]string{"workers:*"})
	require.NoError(t, err)
	require.Len(t, statuses, 2)
	for _, st := range statuses {
		assert.Equal(t, StateRunning, st.ProcessState())
		assert.Greater(t, st.PID, 0)
	}
	origPID := statuses[0].PID

	// Reload adds p3 without disturbing running p1/p2.
	iniWithP3 := ini + "\n[program:p3]\ncommand = /bin/sleep 30\nstopwaitsecs = 2\nstopsignal = TERM\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(iniWithP3), 0644))
	require.NoError(t, d.Reload())

	stP1, err := d.Status([]string{"p1"})
	require.NoError(t, err)
	assert.Equal(t, origPID, stP1[0].PID)

	require.NoError(t, d.StartTargets([]string{"p3"}))
	stP3, err := d.Status([]string{"p3"})
	require.NoError(t, err)
	assert.Equal(t, StateRunning, stP3[0].ProcessState())

	// Unexpected exit transitions to FATAL once startretries exhausted.
	_ = d.StartTargets([]string{"crasher"})
	require.Eventually(t, func() bool {
		sts, err := d.Status([]string{"crasher"})
		return err == nil && len(sts) == 1 && sts[0].ProcessState() == StateFatal
	}, 3*time.Second, 20*time.Millisecond)

	// Clean shutdown stops all running children and closes ShutdownChan.
	require.NoError(t, d.Shutdown())
	select {
	case <-d.ShutdownChan():
	default:
		t.Fatal("expected ShutdownChan to close")
	}
	all, err := d.Status(nil)
	require.NoError(t, err)
	for _, st := range all {
		if st.Name == "crasher" {
			continue
		}
		assert.Equal(t, StateStopped, st.ProcessState(), "program %s should be stopped", st.Name)
	}

	// Verify log output was captured.
	data, err := os.ReadFile(logA)
	require.NoError(t, err)
	assert.Contains(t, string(data), "p1-started")
}

// LOCAL-056: ControlClient + RunControlCommand round-trip against the HTTP JSON handler.
func TestServer_ClientRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "supervisor.ini")
	ini := "[program:sleeper]\ncommand = /bin/sleep 30\nstopwaitsecs = 2\nstopsignal = TERM\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(ini), 0644))

	d, err := NewDaemon(cfgPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Shutdown() })

	client := NewRoundTripperControlClient(handlerRoundTripper{handler: NewControlHandler(d)})
	ctx := context.Background()

	require.NoError(t, client.Ping(ctx))

	var out bytes.Buffer
	require.NoError(t, RunControlCommand(ctx, client, []string{"start", "sleeper"}, &out))
	assert.Contains(t, out.String(), "sleeper")
	assert.Contains(t, out.String(), "RUNNING")
	assert.Equal(t, StateRunning, ParseStatusState(strings.TrimSpace(out.String())))

	out.Reset()
	require.NoError(t, RunControlCommand(ctx, client, []string{"stop", "sleeper"}, &out))
	assert.Contains(t, out.String(), "STOPPED")

	out.Reset()
	require.NoError(t, RunControlCommand(ctx, client, []string{"reload"}, &out))
	assert.Contains(t, out.String(), "reloaded")
}

// LOCAL-056: generated wrapper scripts invoke mup _supervisor instead of an external supervisord binary.
func TestConfigGenerator_WrapperScriptsUseMup(t *testing.T) {
	clusterRoot := t.TempDir()
	versionDir := filepath.Join(clusterRoot, "v8.0")
	topo := &topology.Topology{
		Mongod: []topology.MongodNode{{Host: "localhost", Port: 30000, ReplicaSet: "rs0"}},
	}

	gen := NewConfigGenerator(versionDir, "embed-test", topo, "8.0", filepath.Join(versionDir, "bin"))
	require.NoError(t, gen.GenerateWrapperScripts())

	startBytes, err := os.ReadFile(filepath.Join(versionDir, "mongod-30000", "bin", "start"))
	require.NoError(t, err)
	assert.Contains(t, string(startBytes), "_supervisor serve")
	assert.Contains(t, string(startBytes), "_supervisor ctl")
	assert.NotContains(t, string(startBytes), "supervisor/v1.0.0")

	ctlBytes, err := os.ReadFile(filepath.Join(versionDir, "bin", "supervisorctl"))
	require.NoError(t, err)
	assert.Contains(t, string(ctlBytes), "_supervisor ctl")
}

const local064Deadline = 5 * time.Second

// LOCAL-064: launch records and file barriers expose duplicate and orphan children.
func local064Daemon(t *testing.T) (*Daemon, string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
cd "$1" || exit 2
echo $$ >> launches
trap 'touch terminated; while [ -e hold ] && [ ! -e release ]; do sleep 0.01; done; exit 0' TERM
touch ready
if [ ! -e first ]; then
 touch first
 while [ ! -e crash ]; do sleep 0.01; done
 exit 1
fi
while :; do sleep 0.01; done
`
	scriptPath := filepath.Join(dir, "child.sh")
	require.NoError(t, os.WriteFile(scriptPath, []byte(script), 0700))
	cfgPath := filepath.Join(dir, "supervisor.ini")
	require.NoError(t, os.WriteFile(cfgPath, []byte("[program:child]\ncommand = /bin/sh "+scriptPath+" "+dir+"\nautorestart = unexpected\nstartretries = 5\nstopwaitsecs = 3\nstopsignal = TERM\n"), 0600))
	d, err := NewDaemon(cfgPath)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
		require.NoError(t, d.Shutdown())
		for _, pid := range local064PIDs(t, dir) {
			if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Errorf("cleanup pid %d: %v", pid, err)
			}
		}
	})
	require.NoError(t, d.StartTargets([]string{"child"}))
	require.Eventually(t, func() bool { _, err := os.Stat(filepath.Join(dir, "ready")); return err == nil }, local064Deadline, time.Millisecond)
	return d, dir
}

func local064PIDs(t *testing.T, dir string) []int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "launches"))
	require.NoError(t, err)
	var pids []int
	for _, line := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(line)
		require.NoError(t, err)
		pids = append(pids, pid)
	}
	return pids
}

func local064State(t *testing.T, d *Daemon, state ProcessState) {
	t.Helper()
	require.Eventually(t, func() bool {
		statuses, err := d.Status([]string{"child"})
		return err == nil && len(statuses) == 1 && statuses[0].ProcessState() == state
	}, local064Deadline, time.Millisecond)
}

func local064Backoff(t *testing.T, d *Daemon, dir string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "crash"), nil, 0600))
	local064State(t, d, StateBackoff)
}

func local064NoLaterLaunch(t *testing.T, dir string, count int) {
	t.Helper()
	require.Eventually(t, func() bool { return len(local064PIDs(t, dir)) == count }, local064Deadline, time.Millisecond)
	// Observe beyond the pending first retry's deadline.
	require.Never(t, func() bool { return len(local064PIDs(t, dir)) != count }, 3*restartBackoffBase, stopPollInterval)
}

func TestDaemon_ManualStartDuringBackoffNoDuplicateChild(t *testing.T) {
	t.Run("LOCAL-064", func(t *testing.T) {
		d, dir := local064Daemon(t)
		local064Backoff(t, d, dir)
		require.NoError(t, d.StartTargets([]string{"child"}))
		local064NoLaterLaunch(t, dir, 2)
		pids := local064PIDs(t, dir)
		require.NoError(t, syscall.Kill(pids[1], 0))
		require.NoError(t, d.Shutdown())
		for _, pid := range pids {
			require.True(t, waitForProcessExit(context.Background(), pid, local064Deadline), "orphan pid %d", pid)
		}
	})
}

func TestDaemon_StopDuringBackoff(t *testing.T) {
	t.Run("LOCAL-064", func(t *testing.T) {
		d, dir := local064Daemon(t)
		local064Backoff(t, d, dir)
		require.NoError(t, d.StopTargets([]string{"child"}))
		local064NoLaterLaunch(t, dir, 1)
		local064State(t, d, StateStopped)
	})
}

func TestDaemon_StopStartDuringBackoff(t *testing.T) {
	t.Run("LOCAL-064", func(t *testing.T) {
		d, dir := local064Daemon(t)
		local064Backoff(t, d, dir)
		require.NoError(t, d.StopTargets([]string{"child"}))
		require.NoError(t, d.StartTargets([]string{"child"}))
		local064NoLaterLaunch(t, dir, 2)
		local064State(t, d, StateRunning)
	})
}

func TestDaemon_StartWhileStopping(t *testing.T) {
	t.Run("LOCAL-064", func(t *testing.T) {
		d, dir := local064Daemon(t)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "hold"), nil, 0600))
		stopped := make(chan error, 1)
		go func() { stopped <- d.StopTargets([]string{"child"}) }()
		local064State(t, d, StateStopping)
		require.ErrorContains(t, d.StartTargets([]string{"child"}), "stopping")
		require.Len(t, local064PIDs(t, dir), 1)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
		require.NoError(t, <-stopped)
		local064State(t, d, StateStopped)
		// Bypass the first-launch crash barrier after the intentional stop.
		require.NoError(t, os.WriteFile(filepath.Join(dir, "first"), nil, 0600))
		require.NoError(t, d.StartTargets([]string{"child"}))
		require.Eventually(t, func() bool { return len(local064PIDs(t, dir)) == 2 }, local064Deadline, time.Millisecond)
	})
}

func TestDaemon_ShutdownRejectsConcurrentStart(t *testing.T) {
	t.Run("LOCAL-064", func(t *testing.T) {
		d, dir := local064Daemon(t)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "hold"), nil, 0600))
		d.mu.Lock()
		captured := d.procs["child"]
		d.mu.Unlock()
		shutdown := make(chan error, 1)
		go func() { shutdown <- d.Shutdown() }()
		local064State(t, d, StateStopping)
		require.ErrorContains(t, captured.start(), "shutting down")
		require.ErrorContains(t, d.StartTargets([]string{"child"}), "shutting down")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
		require.NoError(t, <-shutdown)
		require.ErrorContains(t, d.StartTargets([]string{"child"}), "shutting down")
		require.Len(t, local064PIDs(t, dir), 1)
		for _, pid := range local064PIDs(t, dir) {
			require.True(t, waitForProcessExit(context.Background(), pid, local064Deadline))
		}
	})
}
