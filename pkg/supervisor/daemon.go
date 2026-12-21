package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// immediateAliveGrace is a short check window after spawning a child so
	// immediate exec/flag failures surface immediately instead of waiting
	// for multi-second startsecs sleeps.
	immediateAliveGrace = 25 * time.Millisecond
	stopPollInterval    = 10 * time.Millisecond
	restartBackoffBase  = 100 * time.Millisecond
	restartBackoffCap   = 2 * time.Second
)

// Daemon supervises configured child processes in-process.
// LOCAL-055
type Daemon struct {
	mu         sync.Mutex
	configPath string
	cfg        *DaemonConfig
	procs      map[string]*managedProc
	shutdownCh chan struct{}
	shuttingDn bool
}

type managedProc struct {
	mu          sync.Mutex
	spec        *ProgramSpec
	state       ProcessState
	pid         int
	startedAt   time.Time
	description string
	cmd         *exec.Cmd
	done        chan struct{}
	wantRunning bool
	stopReq     bool
	// LOCAL-064: lifecycle ownership and shutdown are guarded by mu.
	generation   uint64
	shuttingDown bool
	retries      int
	stdoutFile   *rotatingLogWriter
	stderrFile   *rotatingLogWriter
}

// NewDaemon loads configPath and constructs a new embedded Daemon.
func NewDaemon(configPath string) (*Daemon, error) {
	cfg, err := ParseConfigFile(configPath)
	if err != nil {
		return nil, err
	}
	d := &Daemon{
		configPath: cfg.ConfigPath,
		cfg:        cfg,
		procs:      make(map[string]*managedProc, len(cfg.Programs)),
		shutdownCh: make(chan struct{}),
	}
	for name, spec := range cfg.Programs {
		d.procs[name] = &managedProc{
			spec:        spec,
			state:       StateStopped,
			description: "Not started",
		}
	}
	return d, nil
}

// Config returns the currently loaded DaemonConfig.
func (d *Daemon) Config() *DaemonConfig {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg
}

// ShutdownChan is closed when Shutdown is triggered.
func (d *Daemon) ShutdownChan() <-chan struct{} {
	return d.shutdownCh
}

// Reload re-parses supervisor.ini and updates program definitions without
// disrupting running programs whose spec did not change.
// LOCAL-055
func (d *Daemon) Reload() error {
	newCfg, err := ParseConfigFile(d.configPath)
	if err != nil {
		return fmt.Errorf("reload config: %w", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.shuttingDn {
		return errors.New("daemon is shutting down")
	}

	var toStop []*managedProc
	for name, proc := range d.procs {
		newSpec, exists := newCfg.Programs[name]
		if !exists {
			toStop = append(toStop, proc)
			delete(d.procs, name)
			continue
		}
		proc.mu.Lock()
		proc.spec = newSpec
		proc.mu.Unlock()
	}
	for name, spec := range newCfg.Programs {
		if _, exists := d.procs[name]; !exists {
			d.procs[name] = &managedProc{
				spec:        spec,
				state:       StateStopped,
				description: "Not started",
			}
		}
	}
	d.cfg = newCfg

	// Stop removed programs outside daemon lock.
	if len(toStop) > 0 {
		d.mu.Unlock()
		var wg sync.WaitGroup
		for _, proc := range toStop {
			wg.Add(1)
			go func(p *managedProc) {
				defer wg.Done()
				p.stop()
			}(proc)
		}
		wg.Wait()
		d.mu.Lock()
	}
	return nil
}

// StartAutoStart starts all programs configured with autostart = true.
func (d *Daemon) StartAutoStart() error {
	d.mu.Lock()
	var names []string
	for name, proc := range d.procs {
		proc.mu.Lock()
		if proc.spec.AutoStart {
			names = append(names, name)
		}
		proc.mu.Unlock()
	}
	d.mu.Unlock()
	if len(names) == 0 {
		return nil
	}
	return d.StartTargets(names)
}

// resolveTargets expands "all" and "<group>:*" into concrete program names.
func (d *Daemon) resolveTargets(targets []string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	seen := make(map[string]bool)
	var resolved []string
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			resolved = append(resolved, name)
		}
	}

	for _, t := range targets {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if t == "all" {
			for name := range d.procs {
				add(name)
			}
			continue
		}
		if strings.HasSuffix(t, ":*") {
			groupName := strings.TrimSuffix(t, ":*")
			members, ok := d.cfg.Groups[groupName]
			if !ok {
				return nil, fmt.Errorf("unknown group %q", groupName)
			}
			for _, m := range members {
				if _, exists := d.procs[m]; exists {
					add(m)
				}
			}
			continue
		}
		if _, ok := d.procs[t]; !ok {
			return nil, fmt.Errorf("no such process: %s", t)
		}
		add(t)
	}
	sort.Strings(resolved)
	return resolved, nil
}

// StartTargets starts one or more programs/groups concurrently.
// LOCAL-055
func (d *Daemon) StartTargets(targets []string) error {
	// LOCAL-064: reject shutdown before dispatch; each child also gates under its lock.
	d.mu.Lock()
	shuttingDown := d.shuttingDn
	d.mu.Unlock()
	if shuttingDown {
		return errors.New("daemon is shutting down")
	}
	names, err := d.resolveTargets(targets)
	if err != nil {
		return err
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, name := range names {
		d.mu.Lock()
		proc := d.procs[name]
		d.mu.Unlock()
		if proc == nil {
			continue
		}
		wg.Add(1)
		go func(n string, p *managedProc) {
			defer wg.Done()
			if startErr := p.start(); startErr != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("%s: %w", n, startErr))
				mu.Unlock()
			}
		}(name, proc)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// StopTargets stops one or more programs/groups concurrently.
// LOCAL-055
func (d *Daemon) StopTargets(targets []string) error {
	names, err := d.resolveTargets(targets)
	if err != nil {
		return err
	}
	var (
		wg sync.WaitGroup
	)
	for _, name := range names {
		d.mu.Lock()
		proc := d.procs[name]
		d.mu.Unlock()
		if proc == nil {
			continue
		}
		wg.Add(1)
		go func(p *managedProc) {
			defer wg.Done()
			p.stop()
		}(proc)
	}
	wg.Wait()
	return nil
}

// RestartTargets stops then starts the named programs/groups concurrently.
func (d *Daemon) RestartTargets(targets []string) error {
	if err := d.StopTargets(targets); err != nil {
		return err
	}
	return d.StartTargets(targets)
}

// Status returns statuses for all programs or the requested targets.
func (d *Daemon) Status(targets []string) ([]*ProcessStatus, error) {
	var names []string
	if len(targets) == 0 {
		d.mu.Lock()
		for name := range d.procs {
			names = append(names, name)
		}
		d.mu.Unlock()
		sort.Strings(names)
	} else {
		var err error
		names, err = d.resolveTargets(targets)
		if err != nil {
			return nil, err
		}
	}

	out := make([]*ProcessStatus, 0, len(names))
	for _, name := range names {
		d.mu.Lock()
		proc := d.procs[name]
		d.mu.Unlock()
		if proc == nil {
			continue
		}
		out = append(out, proc.status())
	}
	return out, nil
}

// Shutdown stops all supervised processes and closes ShutdownChan.
// LOCAL-055
func (d *Daemon) Shutdown() error {
	d.mu.Lock()
	if d.shuttingDn {
		d.mu.Unlock()
		return nil
	}
	d.shuttingDn = true
	procs := make([]*managedProc, 0, len(d.procs))
	// LOCAL-064: mark every child before any stop releases its ownership.
	for _, proc := range d.procs {
		proc.mu.Lock()
		proc.shuttingDown = true
		proc.mu.Unlock()
		procs = append(procs, proc)
	}
	d.mu.Unlock()

	var wg sync.WaitGroup
	for _, proc := range procs {
		wg.Add(1)
		go func(p *managedProc) {
			defer wg.Done()
			p.stop()
		}(proc)
	}
	wg.Wait()

	close(d.shutdownCh)
	return nil
}

func (p *managedProc) status() *ProcessStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	var uptime int64
	if p.state == StateRunning && !p.startedAt.IsZero() {
		uptime = int64(time.Since(p.startedAt).Seconds())
	}
	return &ProcessStatus{
		Name:        p.spec.Name,
		State:       p.state.String(),
		PID:         p.pid,
		Uptime:      uptime,
		Description: p.description,
	}
}

// LOCAL-064: manual starts invalidate pending restart callbacks.
func (p *managedProc) start() error {
	p.mu.Lock()
	if p.shuttingDown {
		p.mu.Unlock()
		return errors.New("daemon is shutting down")
	}
	if p.state == StateStopping {
		p.mu.Unlock()
		return errors.New("process is stopping")
	}
	if p.state == StateRunning || p.state == StateStarting {
		p.mu.Unlock()
		return nil
	}
	p.generation++
	p.wantRunning = true
	p.stopReq = false
	p.retries = 0
	done, err := p.spawnLocked()
	p.mu.Unlock()
	if err != nil {
		return err
	}

	// Check briefly whether the process exited immediately (bad binary/flags)
	// instead of blocking for multi-second startsecs.
	select {
	case <-done:
		p.mu.Lock()
		state := p.state
		desc := p.description
		p.mu.Unlock()
		if state != StateRunning {
			return fmt.Errorf("process exited immediately (%s: %s)", state, desc)
		}
	case <-time.After(immediateAliveGrace):
	}
	return nil
}

func (p *managedProc) spawnLocked() (chan struct{}, error) {
	spec := p.spec
	cmd := exec.Command(spec.Args[0], spec.Args[1:]...)
	if spec.Directory != "" {
		cmd.Dir = spec.Directory
	}
	cmd.Env = mergeEnv(os.Environ(), spec.Environment)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdoutW, stderrW, err := openProgramLogs(spec)
	if err != nil {
		p.state = StateFatal
		p.description = err.Error()
		return nil, err
	}
	if stdoutW != nil {
		cmd.Stdout = stdoutW
	}
	if stderrW != nil {
		cmd.Stderr = stderrW
	}

	p.state = StateStarting
	p.description = "Starting"
	if err := cmd.Start(); err != nil {
		closeLogs(stdoutW, stderrW)
		p.state = StateFatal
		p.pid = 0
		p.description = err.Error()
		return nil, err
	}

	done := make(chan struct{})
	p.cmd = cmd
	p.done = done
	p.pid = cmd.Process.Pid
	p.startedAt = time.Now()
	p.state = StateRunning
	p.description = fmt.Sprintf("pid %d", p.pid)
	p.stdoutFile = stdoutW
	p.stderrFile = stderrW

	go p.monitor(cmd, done, stdoutW, stderrW)
	return done, nil
}

func (p *managedProc) monitor(cmd *exec.Cmd, done chan struct{}, stdoutW, stderrW *rotatingLogWriter) {
	waitErr := cmd.Wait()
	closeLogs(stdoutW, stderrW)

	p.mu.Lock()
	// LOCAL-064: only the current child may mutate lifecycle state.
	if p.cmd != cmd {
		close(done)
		p.mu.Unlock()
		return
	}
	p.cmd = nil
	p.pid = 0
	stoppedIntentionally := p.stopReq || !p.wantRunning
	spec := p.spec
	if stoppedIntentionally {
		p.state = StateStopped
		p.description = "Stopped"
		close(done)
		p.mu.Unlock()
		return
	}

	exitCode := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}

	shouldRestart := false
	switch spec.AutoRestart {
	case "true":
		shouldRestart = true
	case "unexpected":
		shouldRestart = exitCode != 0
	}

	if !shouldRestart {
		p.state = StateExited
		p.description = fmt.Sprintf("Exited (status %d)", exitCode)
		close(done)
		p.mu.Unlock()
		return
	}

	// Reset retry count if the process stayed up longer than StartGrace.
	if spec.StartGrace > 0 && time.Since(p.startedAt) >= spec.StartGrace {
		p.retries = 0
	}
	if p.retries >= spec.StartRetries {
		p.state = StateFatal
		p.description = fmt.Sprintf("Exited too quickly (status %d, retries exhausted)", exitCode)
		close(done)
		p.mu.Unlock()
		return
	}

	p.retries++
	backoff := restartBackoffBase * time.Duration(1<<(p.retries-1))
	if backoff > restartBackoffCap {
		backoff = restartBackoffCap
	}
	generation := p.generation
	p.state = StateBackoff
	p.description = fmt.Sprintf("Backoff (retry %d/%d)", p.retries, spec.StartRetries)
	close(done)
	p.mu.Unlock()

	time.Sleep(backoff)

	p.mu.Lock()
	defer p.mu.Unlock()
	// LOCAL-064: stale sleepers cannot replace a newer child or its state.
	if p.shuttingDown || p.generation != generation || p.state != StateBackoff || p.cmd != nil || p.stopReq || !p.wantRunning {
		return
	}
	if _, err := p.spawnLocked(); err != nil {
		return
	}
}

func (p *managedProc) stop() {
	p.mu.Lock()
	// LOCAL-064: invalidate any BACKOFF callback before releasing the lock.
	p.generation++
	p.wantRunning = false
	p.stopReq = true
	cmd := p.cmd
	done := p.done
	sig := p.spec.StopSignal
	waitLimit := p.spec.StopWait
	if waitLimit <= 0 {
		waitLimit = defaultStopWaitSecs * time.Second
	}
	if cmd == nil || cmd.Process == nil {
		p.state = StateStopped
		p.pid = 0
		p.description = "Stopped"
		p.mu.Unlock()
		return
	}
	pid := cmd.Process.Pid
	p.state = StateStopping
	p.description = fmt.Sprintf("Stopping pid %d", pid)
	p.mu.Unlock()

	// Signal the process group first; fall back to direct PID.
	if err := syscall.Kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(pid, sig)
	}

	select {
	case <-done:
		return
	case <-time.After(waitLimit):
	}

	// Escalate to SIGKILL on the process group.
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func mergeEnv(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if _, overridden := extra[k]; overridden {
			continue
		}
		out = append(out, kv)
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s=%s", k, extra[k]))
	}
	return out
}

type rotatingLogWriter struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	backups  int
	file     *os.File
	written  int64
}

func newRotatingLogWriter(path string, maxBytes int64, backups int) (*rotatingLogWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("create log dir for %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return nil, fmt.Errorf("open log file %s: %w", path, err)
	}
	var size int64
	if info, statErr := f.Stat(); statErr == nil {
		size = info.Size()
	}
	return &rotatingLogWriter{
		path:     path,
		maxBytes: maxBytes,
		backups:  backups,
		file:     f,
		written:  size,
	}, nil
}

func (w *rotatingLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return 0, io.ErrClosedPipe
	}
	if w.maxBytes > 0 && w.written+int64(len(p)) > w.maxBytes {
		_ = w.rotateLocked()
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

func (w *rotatingLogWriter) rotateLocked() error {
	_ = w.file.Close()
	if w.backups > 0 {
		for i := w.backups - 1; i >= 1; i-- {
			src := fmt.Sprintf("%s.%d", w.path, i)
			dst := fmt.Sprintf("%s.%d", w.path, i+1)
			_ = os.Rename(src, dst)
		}
		_ = os.Rename(w.path, fmt.Sprintf("%s.1", w.path))
	} else {
		_ = os.Remove(w.path)
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	w.file = f
	w.written = 0
	return nil
}

func (w *rotatingLogWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

func openProgramLogs(spec *ProgramSpec) (*rotatingLogWriter, *rotatingLogWriter, error) {
	var outW, errW *rotatingLogWriter
	var err error
	if spec.StdoutLog != "" {
		outW, err = newRotatingLogWriter(spec.StdoutLog, spec.LogMaxBytes, spec.LogBackups)
		if err != nil {
			return nil, nil, err
		}
	}
	if spec.StderrLog != "" {
		if spec.StderrLog == spec.StdoutLog && outW != nil {
			errW = outW
		} else {
			errW, err = newRotatingLogWriter(spec.StderrLog, spec.LogMaxBytes, spec.LogBackups)
			if err != nil {
				closeLogs(outW, nil)
				return nil, nil, err
			}
		}
	}
	return outW, errW, nil
}

func closeLogs(a, b *rotatingLogWriter) {
	if a != nil {
		_ = a.Close()
	}
	if b != nil && b != a {
		_ = b.Close()
	}
}

// waitForProcessExit waits up to timeout for pid to disappear.
func waitForProcessExit(ctx context.Context, pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		proc, err := os.FindProcess(pid)
		if err != nil || proc.Signal(syscall.Signal(0)) != nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(stopPollInterval):
		}
	}
	return false
}
