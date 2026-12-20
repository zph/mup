package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// SupervisorSocketName is the per-cluster Unix domain socket name.
	SupervisorSocketName = "supervisor.sock"
	// SupervisorPIDName is the per-cluster daemon PID file name.
	SupervisorPIDName = "supervisor.pid"
	// SupervisorLogName is the per-cluster daemon log file name.
	SupervisorLogName = "supervisor.log"

	controlRequestTimeout = 2 * time.Minute
	daemonReadyTimeout    = 5 * time.Second
	daemonReadyPoll       = 25 * time.Millisecond
)

type targetsRequest struct {
	Targets []string `json:"targets"`
}

type statusResponse struct {
	Processes []*ProcessStatus `json:"processes"`
}

type apiErrorResponse struct {
	Error string `json:"error"`
}

// SocketPath returns the Unix socket path for a supervisor cluster/version directory.
func SocketPath(clusterDir string) string {
	return filepath.Join(clusterDir, SupervisorSocketName)
}

// NewControlHandler builds the HTTP JSON handler backed by d.
// LOCAL-056
func NewControlHandler(d *Daemon) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/ping", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/v1/status", func(w http.ResponseWriter, r *http.Request) {
		var targets []string
		if q := strings.TrimSpace(r.URL.Query().Get("targets")); q != "" {
			targets = strings.Split(q, ",")
		}
		procs, err := d.Status(targets)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiErrorResponse{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, statusResponse{Processes: procs})
	})
	mux.HandleFunc("/v1/start", handleTargets(d.StartTargets))
	mux.HandleFunc("/v1/stop", handleTargets(d.StopTargets))
	mux.HandleFunc("/v1/restart", handleTargets(d.RestartTargets))
	mux.HandleFunc("/v1/reload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, apiErrorResponse{Error: "method not allowed"})
			return
		}
		if err := d.Reload(); err != nil {
			writeJSON(w, http.StatusInternalServerError, apiErrorResponse{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/v1/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, apiErrorResponse{Error: "method not allowed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		go func() {
			_ = d.Shutdown()
		}()
	})
	return mux
}

func handleTargets(fn func([]string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, apiErrorResponse{Error: "method not allowed"})
			return
		}
		var req targetsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, apiErrorResponse{Error: fmt.Sprintf("invalid body: %v", err)})
			return
		}
		if err := fn(req.Targets); err != nil {
			writeJSON(w, http.StatusInternalServerError, apiErrorResponse{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Serve runs the embedded supervisor daemon in the foreground until shutdown
// or termination signal. It listens on the per-cluster Unix domain socket and
// (if configured in [inet_http_server]) on the localhost TCP control port.
// LOCAL-055, LOCAL-056
func Serve(configPath string) error {
	d, err := NewDaemon(configPath)
	if err != nil {
		return err
	}
	cfg := d.Config()
	clusterDir := filepath.Dir(cfg.ConfigPath)

	pidFile := cfg.PIDFile
	if pidFile == "" {
		pidFile = filepath.Join(clusterDir, SupervisorPIDName)
	}
	if err := os.MkdirAll(filepath.Dir(pidFile), 0755); err != nil {
		return fmt.Errorf("create pid directory: %w", err)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0644); err != nil {
		return fmt.Errorf("write pidfile %s: %w", pidFile, err)
	}
	defer func() { _ = os.Remove(pidFile) }()

	handler := NewControlHandler(d)
	var servers []*http.Server

	sockPath := SocketPath(clusterDir)
	_ = os.Remove(sockPath)
	unixLn, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen on unix socket %s: %w", sockPath, err)
	}
	defer func() {
		_ = unixLn.Close()
		_ = os.Remove(sockPath)
	}()
	unixSrv := &http.Server{Handler: handler}
	servers = append(servers, unixSrv)
	go func() { _ = unixSrv.Serve(unixLn) }()

	if cfg.HTTPAddr != "" {
		tcpLn, tcpErr := net.Listen("tcp", cfg.HTTPAddr)
		if tcpErr != nil {
			return fmt.Errorf("listen on control port %s: %w", cfg.HTTPAddr, tcpErr)
		}
		defer func() { _ = tcpLn.Close() }()
		tcpSrv := &http.Server{Handler: handler}
		servers = append(servers, tcpSrv)
		go func() { _ = tcpSrv.Serve(tcpLn) }()
	}

	_ = d.StartAutoStart()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	select {
	case <-d.ShutdownChan():
	case <-sigCh:
		_ = d.Shutdown()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(ctx)
	}
	return nil
}

// ControlClient talks to an embedded supervisor daemon over Unix socket or HTTP.
// LOCAL-056
type ControlClient struct {
	baseURL    string
	httpClient *http.Client
}

// NewUnixControlClient creates a ControlClient communicating over a Unix domain socket.
func NewUnixControlClient(socketPath string) *ControlClient {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &ControlClient{
		baseURL:    "http://supervisor",
		httpClient: &http.Client{Transport: transport, Timeout: controlRequestTimeout},
	}
}

// NewHTTPControlClient creates a ControlClient communicating over HTTP (for example http://127.0.0.1:19001).
func NewHTTPControlClient(serverURL string) *ControlClient {
	return &ControlClient{
		baseURL:    strings.TrimRight(serverURL, "/"),
		httpClient: &http.Client{Timeout: controlRequestTimeout},
	}
}

// NewRoundTripperControlClient builds a ControlClient backed by a custom RoundTripper (used in tests).
func NewRoundTripperControlClient(rt http.RoundTripper) *ControlClient {
	return &ControlClient{
		baseURL:    "http://supervisor",
		httpClient: &http.Client{Transport: rt, Timeout: controlRequestTimeout},
	}
}

// Ping checks whether the supervisor daemon is answering.
func (c *ControlClient) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/ping", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("supervisor ping returned %d", resp.StatusCode)
	}
	return nil
}

// Status returns statuses for all processes or the given target names.
func (c *ControlClient) Status(ctx context.Context, targets []string) ([]*ProcessStatus, error) {
	url := c.baseURL + "/v1/status"
	if len(targets) > 0 {
		url += "?targets=" + strings.Join(targets, ",")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := checkAPIResponse(resp); err != nil {
		return nil, err
	}
	var out statusResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode status response: %w", err)
	}
	return out.Processes, nil
}

// Start starts the given targets concurrently.
func (c *ControlClient) Start(ctx context.Context, targets []string) error {
	return c.postTargets(ctx, "/v1/start", targets)
}

// Stop stops the given targets concurrently.
func (c *ControlClient) Stop(ctx context.Context, targets []string) error {
	return c.postTargets(ctx, "/v1/stop", targets)
}

// Restart restarts the given targets concurrently.
func (c *ControlClient) Restart(ctx context.Context, targets []string) error {
	return c.postTargets(ctx, "/v1/restart", targets)
}

// Reload reloads the daemon configuration from disk.
func (c *ControlClient) Reload(ctx context.Context) error {
	return c.postEmpty(ctx, "/v1/reload")
}

// Shutdown cleanly stops all managed processes and terminates the daemon.
func (c *ControlClient) Shutdown(ctx context.Context) error {
	return c.postEmpty(ctx, "/v1/shutdown")
}

func (c *ControlClient) postTargets(ctx context.Context, path string, targets []string) error {
	body, err := json.Marshal(targetsRequest{Targets: targets})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return checkAPIResponse(resp)
}

func (c *ControlClient) postEmpty(ctx context.Context, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return checkAPIResponse(resp)
}

func checkAPIResponse(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var apiErr apiErrorResponse
	if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
		return errors.New(apiErr.Error)
	}
	return fmt.Errorf("supervisor returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
}

// FormatStatusLine renders a ProcessStatus in standard supervisorctl status format.
func FormatStatusLine(st *ProcessStatus) string {
	if st.PID > 0 {
		return fmt.Sprintf("%-32s %-10s pid %d, uptime %s", st.Name, st.State, st.PID, formatUptime(st.Uptime))
	}
	if st.Description != "" {
		return fmt.Sprintf("%-32s %-10s %s", st.Name, st.State, st.Description)
	}
	return fmt.Sprintf("%-32s %-10s", st.Name, st.State)
}

func formatUptime(seconds int64) string {
	h := seconds / 3600
	m := (seconds % 3600) / 60
	s := seconds % 60
	return fmt.Sprintf("%d:%02d:%02d", h, m, s)
}

// RunControlCommand executes a supervisorctl-compatible command ("start", "stop",
// "restart", "status", "reload", "shutdown") against client and writes output to w.
// LOCAL-056
func RunControlCommand(ctx context.Context, client *ControlClient, args []string, w io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("missing supervisor control command (start|stop|restart|status|reload|shutdown)")
	}
	cmd := strings.ToLower(args[0])
	targets := args[1:]

	switch cmd {
	case "start":
		if len(targets) == 0 {
			return fmt.Errorf("start requires at least one program or group name")
		}
		if err := client.Start(ctx, targets); err != nil {
			return err
		}
		statuses, err := client.Status(ctx, targets)
		if err == nil {
			for _, st := range statuses {
				_, _ = fmt.Fprintln(w, FormatStatusLine(st))
			}
		}
		return nil
	case "stop":
		if len(targets) == 0 {
			return fmt.Errorf("stop requires at least one program or group name")
		}
		if err := client.Stop(ctx, targets); err != nil {
			return err
		}
		statuses, err := client.Status(ctx, targets)
		if err == nil {
			for _, st := range statuses {
				_, _ = fmt.Fprintln(w, FormatStatusLine(st))
			}
		}
		return nil
	case "restart":
		if len(targets) == 0 {
			return fmt.Errorf("restart requires at least one program or group name")
		}
		if err := client.Restart(ctx, targets); err != nil {
			return err
		}
		statuses, err := client.Status(ctx, targets)
		if err == nil {
			for _, st := range statuses {
				_, _ = fmt.Fprintln(w, FormatStatusLine(st))
			}
		}
		return nil
	case "status":
		statuses, err := client.Status(ctx, targets)
		if err != nil {
			return err
		}
		for _, st := range statuses {
			_, _ = fmt.Fprintln(w, FormatStatusLine(st))
		}
		return nil
	case "reload":
		if err := client.Reload(ctx); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(w, "reloaded")
		return nil
	case "shutdown":
		if err := client.Shutdown(ctx); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(w, "shut down")
		return nil
	default:
		return fmt.Errorf("unknown supervisor control command: %s", cmd)
	}
}
