package supervisor

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	defaultStopWaitSecs = 30
	defaultStartRetries = 3
	defaultStartSecs    = 1
	defaultLogMaxBytes  = 50 * 1024 * 1024
	defaultLogBackups   = 10
)

// DaemonConfig is the parsed representation of supervisor.ini and its included files.
// LOCAL-054
type DaemonConfig struct {
	ConfigPath  string
	LogFile     string
	PIDFile     string
	Identifier  string
	HTTPAddr    string
	Programs    map[string]*ProgramSpec
	Groups      map[string][]string
	IncludeSpec []string
}

// ProgramSpec describes one [program:<name>] section.
type ProgramSpec struct {
	Name         string
	Command      string
	Args         []string
	Directory    string
	AutoStart    bool
	AutoRestart  string // "false", "true", "unexpected"
	StartSecs    time.Duration
	StartRetries int
	StopWaitSecs time.Duration
	StopSignal   syscall.Signal
	StdoutLog    string
	StderrLog    string
	LogMaxBytes  int64
	LogBackups   int
	Environment  map[string]string
}

// ParseConfigFile parses a supervisor.ini file and all files referenced via [include].
// LOCAL-054
func ParseConfigFile(configPath string) (*DaemonConfig, error) {
	absPath, err := filepath.Abs(configPath)
	if err != nil {
		return nil, fmt.Errorf("resolve config path %s: %w", configPath, err)
	}

	cfg := &DaemonConfig{
		ConfigPath: absPath,
		Programs:   make(map[string]*ProgramSpec),
		Groups:     make(map[string][]string),
	}

	visited := make(map[string]bool)
	if err := parseINIFile(absPath, cfg, visited); err != nil {
		return nil, err
	}
	return cfg, nil
}

func parseINIFile(path string, cfg *DaemonConfig, visited map[string]bool) error {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if visited[absPath] {
		return nil
	}
	visited[absPath] = true

	f, err := os.Open(absPath)
	if err != nil {
		return fmt.Errorf("open supervisor config %s: %w", absPath, err)
	}
	defer func() { _ = f.Close() }()

	baseDir := filepath.Dir(absPath)
	var section string
	rawSections := make(map[string]map[string]string)
	var sectionOrder []string

	scanner := bufio.NewScanner(f)
	// Allow long command lines (e.g. docker run with many flags)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var pendingKey string
	var pendingVal strings.Builder
	flushPending := func() {
		if pendingKey == "" || section == "" {
			pendingKey = ""
			pendingVal.Reset()
			return
		}
		if rawSections[section] == nil {
			rawSections[section] = make(map[string]string)
			sectionOrder = append(sectionOrder, section)
		}
		rawSections[section][pendingKey] = strings.TrimSpace(pendingVal.String())
		pendingKey = ""
		pendingVal.Reset()
	}

	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if pendingKey != "" {
			// Continuation line from trailing backslash or indented continuation.
			cont := trimmed
			if strings.HasSuffix(cont, "\\") {
				pendingVal.WriteString(" ")
				pendingVal.WriteString(strings.TrimSpace(strings.TrimSuffix(cont, "\\")))
				continue
			}
			pendingVal.WriteString(" ")
			pendingVal.WriteString(cont)
			flushPending()
			continue
		}

		if trimmed == "" || strings.HasPrefix(trimmed, ";") || strings.HasPrefix(trimmed, "#") {
			continue
		}

		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			flushPending()
			section = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			if rawSections[section] == nil {
				rawSections[section] = make(map[string]string)
				sectionOrder = append(sectionOrder, section)
			}
			continue
		}

		eqIdx := strings.IndexByte(trimmed, '=')
		if eqIdx < 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:eqIdx]))
		val := strings.TrimSpace(trimmed[eqIdx+1:])
		if strings.HasSuffix(val, "\\") {
			pendingKey = key
			pendingVal.WriteString(strings.TrimSpace(strings.TrimSuffix(val, "\\")))
			continue
		}
		if section != "" {
			if rawSections[section] == nil {
				rawSections[section] = make(map[string]string)
				sectionOrder = append(sectionOrder, section)
			}
			rawSections[section][key] = val
		}
	}
	flushPending()
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read supervisor config %s: %w", absPath, err)
	}

	var includePatterns []string
	for _, sec := range sectionOrder {
		kv := rawSections[sec]
		switch {
		case sec == "supervisord":
			if v := kv["logfile"]; v != "" {
				cfg.LogFile = v
			}
			if v := kv["pidfile"]; v != "" {
				cfg.PIDFile = v
			}
			if v := kv["identifier"]; v != "" {
				cfg.Identifier = v
			}
		case sec == "inet_http_server":
			if v := kv["port"]; v != "" {
				cfg.HTTPAddr = v
			}
		case sec == "include":
			if v := kv["files"]; v != "" {
				for _, field := range strings.Fields(v) {
					includePatterns = append(includePatterns, field)
				}
			}
		case strings.HasPrefix(sec, "program:"):
			name := strings.TrimSpace(strings.TrimPrefix(sec, "program:"))
			if name == "" {
				continue
			}
			spec, err := buildProgramSpec(name, kv)
			if err != nil {
				return fmt.Errorf("parse [program:%s] in %s: %w", name, absPath, err)
			}
			cfg.Programs[name] = spec
		case strings.HasPrefix(sec, "group:"):
			name := strings.TrimSpace(strings.TrimPrefix(sec, "group:"))
			if name == "" {
				continue
			}
			var members []string
			for _, p := range strings.Split(kv["programs"], ",") {
				p = strings.TrimSpace(p)
				if p != "" {
					members = append(members, p)
				}
			}
			cfg.Groups[name] = members
		}
	}

	for _, pattern := range includePatterns {
		cfg.IncludeSpec = append(cfg.IncludeSpec, pattern)
		fullPattern := pattern
		if !filepath.IsAbs(fullPattern) {
			fullPattern = filepath.Join(baseDir, fullPattern)
		}
		matches, err := filepath.Glob(fullPattern)
		if err != nil {
			return fmt.Errorf("invalid include glob %q in %s: %w", pattern, absPath, err)
		}
		for _, match := range matches {
			if err := parseINIFile(match, cfg, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

func buildProgramSpec(name string, kv map[string]string) (*ProgramSpec, error) {
	cmdStr := kv["command"]
	if cmdStr == "" {
		return nil, fmt.Errorf("missing command")
	}
	args, err := splitCommand(cmdStr)
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("empty command")
	}

	spec := &ProgramSpec{
		Name:         name,
		Command:      cmdStr,
		Args:         args,
		Directory:    kv["directory"],
		AutoStart:    parseBool(kv["autostart"], false),
		AutoRestart:  strings.ToLower(kv["autorestart"]),
		StartSecs:    time.Duration(parseInt(kv["startsecs"], defaultStartSecs)) * time.Second,
		StartRetries: parseInt(kv["startretries"], defaultStartRetries),
		StopWaitSecs: time.Duration(parseInt(kv["stopwaitsecs"], defaultStopWaitSecs)) * time.Second,
		StopSignal:   parseSignal(kv["stopsignal"]),
		StdoutLog:    kv["stdout_logfile"],
		StderrLog:    kv["stderr_logfile"],
		LogMaxBytes:  parseByteSize(kv["stdout_logfile_maxbytes"], defaultLogMaxBytes),
		LogBackups:   parseInt(kv["stdout_logfile_backups"], defaultLogBackups),
		Environment:  parseEnvironment(kv["environment"]),
	}
	if spec.AutoRestart == "" {
		spec.AutoRestart = "unexpected"
	}
	return spec, nil
}

// splitCommand splits a shell-like command line supporting single and double quotes.
func splitCommand(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inArg := false
	var quote rune

	for i := 0; i < len(s); i++ {
		ch := rune(s[i])
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			if quote == '"' && ch == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			cur.WriteRune(ch)
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			inArg = true
		case ' ', '\t':
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		case '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				inArg = true
			}
		default:
			cur.WriteRune(ch)
			inArg = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in command %q", s)
	}
	if inArg {
		args = append(args, cur.String())
	}
	return args, nil
}

// parseEnvironment parses supervisord environment strings like HOME="/a",USER="b".
func parseEnvironment(raw string) map[string]string {
	env := make(map[string]string)
	if strings.TrimSpace(raw) == "" {
		return env
	}
	var parts []string
	var cur strings.Builder
	var quote rune
	for i := 0; i < len(raw); i++ {
		ch := rune(raw[i])
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				cur.WriteRune(ch)
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case ',':
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(ch)
		}
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), "\"'")
		if k != "" {
			env[k] = v
		}
	}
	return env
}

func parseBool(s string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		return def
	}
}

func parseInt(s string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return v
}

func parseByteSize(s string, def int64) int64 {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" {
		return def
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "GB"):
		mult = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "GB")
	case strings.HasSuffix(s, "MB"):
		mult = 1024 * 1024
		s = strings.TrimSuffix(s, "MB")
	case strings.HasSuffix(s, "KB"):
		mult = 1024
		s = strings.TrimSuffix(s, "KB")
	}
	v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || v < 0 {
		return def
	}
	return v * mult
}

func parseSignal(s string) syscall.Signal {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "INT", "SIGINT":
		return syscall.SIGINT
	case "HUP", "SIGHUP":
		return syscall.SIGHUP
	case "QUIT", "SIGQUIT":
		return syscall.SIGQUIT
	case "KILL", "SIGKILL":
		return syscall.SIGKILL
	case "USR1", "SIGUSR1":
		return syscall.SIGUSR1
	case "USR2", "SIGUSR2":
		return syscall.SIGUSR2
	default:
		return syscall.SIGTERM
	}
}
