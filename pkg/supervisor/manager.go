package supervisor

import (
	"context"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultSupervisorBasePort is the starting port for supervisor HTTP API scanning
	DefaultSupervisorBasePort = 39001
	// MaxSupervisorPortScanAttempts limits how many ports to try
	MaxSupervisorPortScanAttempts = 100

	// supervisorBinaryEnv overrides the executable used when spawning the
	// embedded supervisor daemon (useful in tests where os.Executable is a test binary).
	supervisorBinaryEnv = "MUP_SUPERVISOR_BIN"

	daemonStartPoll = 10 * time.Millisecond
	daemonStopPoll  = 25 * time.Millisecond
)

// Manager controls the embedded mup supervisor daemon for a cluster.
// LOCAL-056
type Manager struct {
	clusterDir  string
	clusterName string
	configPath  string
	socketPath  string
	binaryPath  string // Path to mup executable
	httpPort    int    // HTTP server port for this cluster
	client      *ControlClient
}

// ProcessStatus represents the state of a supervised process
type ProcessStatus struct {
	Name        string `json:"name"`
	State       string `json:"state"` // RUNNING, STOPPED, STARTING, FATAL, etc.
	PID         int    `json:"pid"`
	Uptime      int64  `json:"uptime"`
	Description string `json:"description"`
}

// ResolveMupBinary returns the path to the current mup executable.
// LOCAL-056
func ResolveMupBinary() (string, error) {
	if override := strings.TrimSpace(os.Getenv(supervisorBinaryEnv)); override != "" {
		return override, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve mup executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved, nil
	}
	return exe, nil
}

// NewManager creates a new embedded supervisor manager for a cluster.
func NewManager(clusterDir, clusterName string) (*Manager, error) {
	configPath := filepath.Join(clusterDir, "supervisor.ini")
	binaryPath, err := ResolveMupBinary()
	if err != nil {
		return nil, err
	}

	// Calculate HTTP port for this cluster (same logic as ConfigGenerator)
	// Use clusterDir (which includes version) to allow multiple supervisors during upgrade
	httpPort := getSupervisorHTTPPort(clusterDir)
	socketPath := SocketPath(clusterDir)

	return &Manager{
		clusterDir:  clusterDir,
		clusterName: clusterName,
		configPath:  configPath,
		socketPath:  socketPath,
		binaryPath:  binaryPath,
		httpPort:    httpPort,
		client:      NewUnixControlClient(socketPath),
	}, nil
}

// LoadManager loads an existing supervisor manager.
// clusterDir can be either:
// - A version-specific directory (e.g., ~/.mup/storage/clusters/test/v7.0)
// - A cluster root directory (e.g., ~/.mup/storage/clusters/test) - will use "current" symlink
func LoadManager(clusterDir, clusterName string) (*Manager, error) {
	// Check if clusterDir has a supervisor.ini - if not, try "current" symlink
	configPath := filepath.Join(clusterDir, "supervisor.ini")
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		// Try using "current" symlink
		currentDir := filepath.Join(clusterDir, "current")
		if _, err := os.Stat(filepath.Join(currentDir, "supervisor.ini")); err == nil {
			clusterDir = currentDir
			configPath = filepath.Join(currentDir, "supervisor.ini")
		} else {
			return nil, fmt.Errorf("supervisor config not found at %s or %s/current/supervisor.ini",
				configPath, clusterDir)
		}
	}

	// Read the port from the existing config file (for backwards compatibility)
	httpPort, err := readPortFromConfig(configPath)
	if err != nil {
		httpPort = getSupervisorHTTPPort(clusterDir)
	}

	binaryPath, err := ResolveMupBinary()
	if err != nil {
		return nil, err
	}

	socketPath := SocketPath(clusterDir)
	return &Manager{
		clusterDir:  clusterDir,
		clusterName: clusterName,
		configPath:  configPath,
		socketPath:  socketPath,
		binaryPath:  binaryPath,
		httpPort:    httpPort,
		client:      NewUnixControlClient(socketPath),
	}, nil
}

func (m *Manager) controlClient() *ControlClient {
	if m.client != nil {
		if _, err := os.Stat(m.socketPath); err == nil {
			return m.client
		}
	}
	if m.httpPort > 0 {
		return NewHTTPControlClient(fmt.Sprintf("http://127.0.0.1:%d", m.httpPort))
	}
	return NewUnixControlClient(m.socketPath)
}

// IsRunning checks if the supervisor daemon is running for this cluster.
func (m *Manager) IsRunning() bool {
	pidFile := filepath.Join(m.clusterDir, SupervisorPIDName)
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		return false
	}

	var pid int
	if _, err := fmt.Sscanf(string(pidBytes), "%d", &pid); err != nil {
		return false
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}

	return process.Signal(syscall.Signal(0)) == nil
}

// Start spawns the embedded mup supervisor daemon and polls rapidly until
// its control socket responds.
// LOCAL-056
func (m *Manager) Start(ctx context.Context) error {
	if m.IsRunning() {
		fmt.Printf("Supervisor already running for cluster %s\n", m.clusterName)
		return nil
	}

	fmt.Printf("Starting supervisor daemon for cluster %s...\n", m.clusterName)

	logPath := filepath.Join(m.clusterDir, SupervisorLogName)
	if err := os.MkdirAll(m.clusterDir, 0755); err != nil {
		return fmt.Errorf("create supervisor directory: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("open supervisor log %s: %w", logPath, err)
	}

	cmd := exec.Command(m.binaryPath, "_supervisor", "serve", "-c", m.configPath)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("failed to start supervisor daemon: %w", err)
	}
	_ = logFile.Close()
	_ = cmd.Process.Release()

	if err := WaitForDaemonReady(ctx, m.controlClient, daemonReadyTimeout, daemonStartPoll); err != nil {
		return fmt.Errorf("supervisor daemon failed to start - check %s: %w", logPath, err)
	}

	fmt.Printf("  ✓ Supervisor daemon started\n")
	return nil
}

// WaitForDaemonReady polls Ping until the daemon answers or timeout expires.
func WaitForDaemonReady(ctx context.Context, getClient func() *ControlClient, timeout, poll time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		err := getClient().Ping(pingCtx)
		cancel()
		if err == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for supervisor control API: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// Stop stops the supervisor daemon and all managed processes.
func (m *Manager) Stop(ctx context.Context) error {
	if !m.IsRunning() {
		return nil
	}

	fmt.Printf("Stopping supervisor daemon for cluster %s...\n", m.clusterName)

	shutdownCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := m.controlClient().Shutdown(shutdownCtx); err != nil {
		// Fall back to SIGTERM on PID if control socket is unreachable.
		if pid, pidErr := m.readPID(); pidErr == nil {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		} else {
			return fmt.Errorf("failed to stop supervisor: %w", err)
		}
	}

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if !m.IsRunning() {
			fmt.Printf("  ✓ Supervisor daemon stopped\n")
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(daemonStopPoll):
		}
	}

	fmt.Printf("  ⚠️  Graceful shutdown timed out, attempting force kill...\n")
	if err := m.ForceKill(); err != nil {
		return fmt.Errorf("supervisor did not stop within 30 seconds and force kill failed: %w", err)
	}

	fmt.Printf("  ✓ Supervisor daemon stopped (force killed)\n")
	return nil
}

func (m *Manager) readPID() (int, error) {
	pidFile := filepath.Join(m.clusterDir, SupervisorPIDName)
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, fmt.Errorf("failed to read PID file: %w", err)
	}
	var pid int
	if _, err := fmt.Sscanf(string(pidBytes), "%d", &pid); err != nil {
		return 0, fmt.Errorf("failed to parse PID: %w", err)
	}
	return pid, nil
}

// ForceKill forcefully kills the supervisor daemon using SIGKILL.
func (m *Manager) ForceKill() error {
	pid, err := m.readPID()
	if err != nil {
		return err
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("failed to find process: %w", err)
	}
	if err := process.Kill(); err != nil {
		return fmt.Errorf("failed to kill process: %w", err)
	}
	if !waitForProcessExit(context.Background(), pid, 2*time.Second) {
		return fmt.Errorf("process still running after kill")
	}
	return nil
}

// StartProcess starts a specific process.
func (m *Manager) StartProcess(name string) error {
	if err := m.controlClient().Start(context.Background(), []string{name}); err != nil {
		return fmt.Errorf("failed to start process %s: %w", name, err)
	}
	return nil
}

// StartProcesses starts multiple processes in parallel.
func (m *Manager) StartProcesses(names []string) error {
	if len(names) == 0 {
		return nil
	}
	if err := m.controlClient().Start(context.Background(), names); err != nil {
		return fmt.Errorf("failed to start processes: %w", err)
	}
	return nil
}

// StopProcess stops a specific process.
func (m *Manager) StopProcess(name string) error {
	if err := m.controlClient().Stop(context.Background(), []string{name}); err != nil {
		return fmt.Errorf("failed to stop process %s: %w", name, err)
	}
	return nil
}

// StopProcesses stops multiple processes in parallel.
func (m *Manager) StopProcesses(names []string) error {
	if len(names) == 0 {
		return nil
	}
	if err := m.controlClient().Stop(context.Background(), names); err != nil {
		return fmt.Errorf("failed to stop processes: %w", err)
	}
	return nil
}

// RestartProcess restarts a specific process.
func (m *Manager) RestartProcess(name string) error {
	if err := m.controlClient().Restart(context.Background(), []string{name}); err != nil {
		return fmt.Errorf("failed to restart process %s: %w", name, err)
	}
	return nil
}

// GetProcessStatus returns the status of a process.
func (m *Manager) GetProcessStatus(name string) (*ProcessStatus, error) {
	statuses, err := m.controlClient().Status(context.Background(), []string{name})
	if err != nil {
		return nil, fmt.Errorf("failed to get status for %s: %w", name, err)
	}
	if len(statuses) == 0 {
		return nil, fmt.Errorf("no status returned for %s", name)
	}
	return statuses[0], nil
}

// GetAllProcesses returns status for all processes.
func (m *Manager) GetAllProcesses() ([]*ProcessStatus, error) {
	statuses, err := m.controlClient().Status(context.Background(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get all process status: %w", err)
	}
	return statuses, nil
}

// StartGroup starts all processes in a group.
func (m *Manager) StartGroup(groupName string) error {
	if err := m.controlClient().Start(context.Background(), []string{groupName + ":*"}); err != nil {
		return fmt.Errorf("failed to start group %s: %w", groupName, err)
	}
	return nil
}

// StopGroup stops all processes in a group.
func (m *Manager) StopGroup(groupName string) error {
	if err := m.controlClient().Stop(context.Background(), []string{groupName + ":*"}); err != nil {
		return fmt.Errorf("failed to stop group %s: %w", groupName, err)
	}
	return nil
}

// Reload reloads the supervisor configuration.
func (m *Manager) Reload() error {
	if err := m.controlClient().Reload(context.Background()); err != nil {
		return fmt.Errorf("failed to reload config: %w", err)
	}
	return nil
}

// readPortFromConfig reads the HTTP port from an existing supervisor.ini file.
func readPortFromConfig(configPath string) (int, error) {
	content, err := os.ReadFile(configPath)
	if err != nil {
		return 0, fmt.Errorf("failed to read config: %w", err)
	}

	lines := strings.Split(string(content), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "port = 127.0.0.1:") {
			portStr := strings.TrimPrefix(line, "port = 127.0.0.1:")
			port, err := strconv.Atoi(portStr)
			if err != nil {
				return 0, fmt.Errorf("failed to parse port from config: %w", err)
			}
			return port, nil
		}
	}

	return 0, fmt.Errorf("port not found in config")
}

// GetSupervisorHTTPPortForDir generates a unique HTTP port for this cluster's supervisor.
func GetSupervisorHTTPPortForDir(clusterDir string) int {
	h := fnv.New32a()
	h.Write([]byte(clusterDir))
	hash := h.Sum32()
	return 19000 + int(hash%1000)
}

func getSupervisorHTTPPort(clusterDir string) int {
	return GetSupervisorHTTPPortForDir(clusterDir)
}

// FindAvailablePort scans from DefaultSupervisorBasePort to find an available TCP port.
func FindAvailablePort() (int, error) {
	for i := 0; i < MaxSupervisorPortScanAttempts; i++ {
		port := DefaultSupervisorBasePort + i
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			continue
		}
		_ = listener.Close()
		return port, nil
	}
	return 0, fmt.Errorf("no available port found in range %d-%d",
		DefaultSupervisorBasePort, DefaultSupervisorBasePort+MaxSupervisorPortScanAttempts-1)
}
