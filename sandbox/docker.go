package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultContainerName  = "signal-agent-sandbox"
	DefaultWorkspaceDir   = "/workspace"
	DefaultMaxDiskMB      = 2048
	DefaultCommandTimeout = 30 * time.Second
	MaxCommandTimeout     = 120 * time.Second
	DefaultMaxOutputBytes = 16000
	DefaultMaxReadBytes   = 32000
	DefaultMaxBinaryBytes = 25 * 1024 * 1024
)

type Config struct {
	ContainerName  string
	WorkspaceDir   string
	DockerBinary   string
	UseSudo        bool
	MaxDiskMB      int
	DefaultTimeout time.Duration
	MaxOutputBytes int
}

type CommandResult struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exit_code"`
	TimedOut bool   `json:"timed_out,omitempty"`
}

type StatusInfo struct {
	ContainerName string `json:"container_name"`
	Running       bool   `json:"running"`
	WorkspaceDir  string `json:"workspace_dir"`
	DiskUsedMB    int    `json:"disk_used_mb"`
	MaxDiskMB     int    `json:"max_disk_mb"`
	MemoryLimit   string `json:"memory_limit,omitempty"`
	CPULimit      string `json:"cpu_limit,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

type Runner interface {
	RunCommand(ctx context.Context, command, workdir string, timeoutSeconds int) (CommandResult, error)
	ReadFile(ctx context.Context, filePath string, maxBytes int) (string, error)
	ReadBinaryFile(ctx context.Context, filePath string, maxBytes int) ([]byte, error)
	WriteFile(ctx context.Context, filePath, content string, appendMode bool) error
	ListFiles(ctx context.Context, dirPath string) (string, error)
	Status(ctx context.Context) (StatusInfo, error)
	ResetWorkspace(ctx context.Context) error
	LogEvent(ctx context.Context, message string)
}

type execOutput struct {
	stdout      string
	stdoutBytes []byte
	stderr      string
	exitCode    int
	timedOut    bool
}

type execFunc func(ctx context.Context, stdin string, name string, args ...string) (execOutput, error)

type DockerSandbox struct {
	containerName  string
	workspaceDir   string
	dockerBinary   string
	useSudo        bool
	maxDiskMB      int
	defaultTimeout time.Duration
	maxOutputBytes int
	runCmd         execFunc
}

func NewDockerSandbox(cfg Config) *DockerSandbox {
	containerName := strings.TrimSpace(cfg.ContainerName)
	if containerName == "" {
		containerName = DefaultContainerName
	}

	workspaceDir := strings.TrimSpace(cfg.WorkspaceDir)
	if workspaceDir == "" {
		workspaceDir = DefaultWorkspaceDir
	}
	workspaceDir = path.Clean(workspaceDir)

	dockerBinary := strings.TrimSpace(cfg.DockerBinary)
	if dockerBinary == "" {
		dockerBinary = "docker"
	}

	maxDiskMB := cfg.MaxDiskMB
	if maxDiskMB == 0 {
		maxDiskMB = DefaultMaxDiskMB
	}

	defaultTimeout := cfg.DefaultTimeout
	if defaultTimeout <= 0 {
		defaultTimeout = DefaultCommandTimeout
	}

	maxOutputBytes := cfg.MaxOutputBytes
	if maxOutputBytes <= 0 {
		maxOutputBytes = DefaultMaxOutputBytes
	}

	return &DockerSandbox{
		containerName:  containerName,
		workspaceDir:   workspaceDir,
		dockerBinary:   dockerBinary,
		useSudo:        cfg.UseSudo,
		maxDiskMB:      maxDiskMB,
		defaultTimeout: defaultTimeout,
		maxOutputBytes: maxOutputBytes,
		runCmd:         defaultExec,
	}
}

func defaultExec(ctx context.Context, stdin string, name string, args ...string) (execOutput, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	rawOut := stdout.Bytes()
	out := execOutput{
		stdout:      string(rawOut),
		stdoutBytes: append([]byte(nil), rawOut...),
		stderr:      stderr.String(),
	}

	if err == nil {
		return out, nil
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		out.timedOut = true
		out.exitCode = -1
		return out, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		out.exitCode = exitErr.ExitCode()
		return out, nil
	}

	return out, err
}

func (s *DockerSandbox) docker(ctx context.Context, stdin string, args ...string) (execOutput, error) {
	if s.useSudo {
		fullArgs := append([]string{"-n", s.dockerBinary}, args...)
		return s.runCmd(ctx, stdin, "sudo", fullArgs...)
	}
	return s.runCmd(ctx, stdin, s.dockerBinary, args...)
}

func (s *DockerSandbox) ResolvePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		return s.workspaceDir
	}
	if strings.HasPrefix(trimmed, "/") {
		return path.Clean(trimmed)
	}
	return path.Clean(path.Join(s.workspaceDir, trimmed))
}

func (s *DockerSandbox) diskUsedMB(ctx context.Context) (int, error) {
	out, err := s.docker(ctx, "", "exec", s.containerName, "sh", "-c",
		`du -sm "$1" /home/agent /tmp 2>/dev/null | awk '{sum += $1} END {print sum + 0}'`,
		"--", s.workspaceDir)
	if err != nil {
		return 0, err
	}
	if out.exitCode != 0 {
		return 0, fmt.Errorf("check disk usage failed: %s", strings.TrimSpace(out.stderr))
	}
	used, err := strconv.Atoi(strings.TrimSpace(out.stdout))
	if err != nil {
		return 0, fmt.Errorf("parse disk usage %q: %w", strings.TrimSpace(out.stdout), err)
	}
	return used, nil
}

func (s *DockerSandbox) checkDiskQuota(ctx context.Context, allowCleanupCommand string) error {
	if s.maxDiskMB <= 0 {
		return nil
	}

	usedMB, err := s.diskUsedMB(ctx)
	if err != nil {
		return nil
	}
	if usedMB < s.maxDiskMB {
		return nil
	}

	if allowCleanupCommand != "" && isCleanupCommand(allowCleanupCommand) {
		return nil
	}

	return fmt.Errorf(
		"sandbox disk quota exceeded (%d MB used / %d MB limit); delete unused files or ask the admin to run /sandbox-reset",
		usedMB,
		s.maxDiskMB,
	)
}

func isCleanupCommand(command string) bool {
	lower := strings.ToLower(strings.TrimSpace(command))
	for _, token := range []string{"rm ", "rm\t", "unlink ", "truncate ", "du ", "df ", "ls "} {
		if strings.HasPrefix(lower, token) || strings.Contains(lower, " "+token) || strings.Contains(lower, ";"+token) || strings.Contains(lower, "&&"+token) {
			return true
		}
	}
	return strings.Contains(lower, "-delete")
}

func (s *DockerSandbox) RunCommand(ctx context.Context, command, workdir string, timeoutSeconds int) (CommandResult, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return CommandResult{}, fmt.Errorf("command cannot be empty")
	}

	if err := s.checkDiskQuota(ctx, command); err != nil {
		return CommandResult{}, err
	}

	timeout := s.defaultTimeout
	if timeoutSeconds > 0 {
		timeout = time.Duration(timeoutSeconds) * time.Second
	}
	if timeout > MaxCommandTimeout {
		timeout = MaxCommandTimeout
	}

	resolvedDir := s.ResolvePath(workdir)

	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out, err := s.docker(cmdCtx, "", "exec", "-w", resolvedDir, s.containerName, "bash", "-lc", command)
	if err != nil {
		return CommandResult{}, fmt.Errorf("docker exec failed: %w", err)
	}

	return CommandResult{
		Stdout:   truncateOutput(out.stdout, s.maxOutputBytes),
		Stderr:   truncateOutput(out.stderr, s.maxOutputBytes),
		ExitCode: out.exitCode,
		TimedOut: out.timedOut,
	}, nil
}

func (s *DockerSandbox) ReadFile(ctx context.Context, filePath string, maxBytes int) (string, error) {
	if strings.TrimSpace(filePath) == "" {
		return "", fmt.Errorf("path cannot be empty")
	}
	if maxBytes <= 0 || maxBytes > DefaultMaxReadBytes {
		maxBytes = DefaultMaxReadBytes
	}

	resolved := s.ResolvePath(filePath)
	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	out, err := s.docker(cmdCtx, "", "exec", s.containerName, "sh", "-c",
		`if [ ! -f "$1" ]; then echo "file not found: $1" >&2; exit 1; fi; head -c "$2" -- "$1"`,
		"--", resolved, strconv.Itoa(maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read file failed: %w", err)
	}
	if out.exitCode != 0 {
		msg := strings.TrimSpace(out.stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", out.exitCode)
		}
		return "", fmt.Errorf("read file %s: %s", resolved, msg)
	}

	if len(out.stdout) > maxBytes {
		return out.stdout[:maxBytes] + fmt.Sprintf("\n... [truncated at %d bytes]", maxBytes), nil
	}
	return out.stdout, nil
}

func (s *DockerSandbox) ReadBinaryFile(ctx context.Context, filePath string, maxBytes int) ([]byte, error) {
	if strings.TrimSpace(filePath) == "" {
		return nil, fmt.Errorf("path cannot be empty")
	}
	if maxBytes <= 0 || maxBytes > DefaultMaxBinaryBytes {
		maxBytes = DefaultMaxBinaryBytes
	}

	resolved := s.ResolvePath(filePath)
	cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	script := `if [ ! -f "$1" ]; then echo "file not found: $1" >&2; exit 1; fi
size=$(wc -c < "$1")
if [ "$size" -gt "$2" ]; then echo "file too large: ${size} bytes (max $2 bytes)" >&2; exit 2; fi
cat -- "$1"`

	out, err := s.docker(cmdCtx, "", "exec", s.containerName, "sh", "-c",
		script, "--", resolved, strconv.Itoa(maxBytes))
	if err != nil {
		return nil, fmt.Errorf("read binary file failed: %w", err)
	}
	if out.exitCode != 0 {
		msg := strings.TrimSpace(out.stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", out.exitCode)
		}
		return nil, fmt.Errorf("read file %s: %s", resolved, msg)
	}

	data := out.stdoutBytes
	if data == nil && len(out.stdout) > 0 {
		data = []byte(out.stdout)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("file %s is empty", resolved)
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("file %s exceeds max size of %d bytes", resolved, maxBytes)
	}
	return data, nil
}

func (s *DockerSandbox) WriteFile(ctx context.Context, filePath, content string, appendMode bool) error {
	if strings.TrimSpace(filePath) == "" {
		return fmt.Errorf("path cannot be empty")
	}

	if err := s.checkDiskQuota(ctx, ""); err != nil {
		return err
	}

	resolved := s.ResolvePath(filePath)
	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	script := `mkdir -p "$(dirname -- "$1")" && cat > "$1"`
	if appendMode {
		script = `mkdir -p "$(dirname -- "$1")" && cat >> "$1"`
	}

	out, err := s.docker(cmdCtx, content, "exec", "-i", s.containerName, "sh", "-c", script, "--", resolved)
	if err != nil {
		return fmt.Errorf("write file failed: %w", err)
	}
	if out.exitCode != 0 {
		msg := strings.TrimSpace(out.stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", out.exitCode)
		}
		return fmt.Errorf("write file %s: %s", resolved, msg)
	}
	return nil
}

func (s *DockerSandbox) ListFiles(ctx context.Context, dirPath string) (string, error) {
	resolved := s.ResolvePath(dirPath)
	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	out, err := s.docker(cmdCtx, "", "exec", s.containerName, "sh", "-c",
		`ls -la -- "$1"`, "--", resolved)
	if err != nil {
		return "", fmt.Errorf("list files failed: %w", err)
	}
	if out.exitCode != 0 {
		msg := strings.TrimSpace(out.stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", out.exitCode)
		}
		return "", fmt.Errorf("list files %s: %s", resolved, msg)
	}

	return truncateOutput(out.stdout, s.maxOutputBytes), nil
}

func (s *DockerSandbox) Status(ctx context.Context) (StatusInfo, error) {
	info := StatusInfo{
		ContainerName: s.containerName,
		WorkspaceDir:  s.workspaceDir,
		MaxDiskMB:     s.maxDiskMB,
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	out, err := s.docker(cmdCtx, "", "inspect", "--format",
		"{{.State.Running}}|{{.HostConfig.Memory}}|{{.HostConfig.NanoCpus}}", s.containerName)
	if err != nil {
		info.Detail = err.Error()
		return info, err
	}
	if out.exitCode != 0 {
		info.Detail = strings.TrimSpace(out.stderr)
		return info, nil
	}

	parts := strings.Split(strings.TrimSpace(out.stdout), "|")
	if len(parts) >= 1 {
		info.Running = parts[0] == "true"
	}
	if len(parts) >= 2 {
		if memBytes, err := strconv.ParseInt(parts[1], 10, 64); err == nil && memBytes > 0 {
			info.MemoryLimit = fmt.Sprintf("%d MB", memBytes/(1024*1024))
		}
	}
	if len(parts) >= 3 {
		if nanoCPUs, err := strconv.ParseInt(parts[2], 10, 64); err == nil && nanoCPUs > 0 {
			info.CPULimit = fmt.Sprintf("%.2f cores", float64(nanoCPUs)/1e9)
		}
	}

	if info.Running {
		if usedMB, err := s.diskUsedMB(cmdCtx); err == nil {
			info.DiskUsedMB = usedMB
		}
	}

	return info, nil
}

func (s *DockerSandbox) ResetWorkspace(ctx context.Context) error {
	cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := s.docker(cmdCtx, "", "exec", s.containerName, "sh", "-c",
		`find "$1" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} + && (find /tmp -mindepth 1 -maxdepth 1 -exec rm -rf -- {} + 2>/dev/null || true)`,
		"--", s.workspaceDir)
	if err != nil {
		return fmt.Errorf("reset workspace failed: %w", err)
	}
	if out.exitCode != 0 {
		msg := strings.TrimSpace(out.stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", out.exitCode)
		}
		return fmt.Errorf("reset workspace: %s", msg)
	}
	s.LogEvent(ctx, "workspace reset")
	return nil
}

// LogEvent writes a timestamped line to the container's PID 1 stdout so it appears
// in `docker logs <container>` with Docker's built-in log rotation. Best-effort only.
func (s *DockerSandbox) LogEvent(ctx context.Context, message string) {
	message = strings.TrimSpace(message)
	if message == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	logCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	line := fmt.Sprintf("[%s] %s\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"), message)
	_, _ = s.docker(logCtx, line, "exec", "-i", s.containerName, "sh", "-c", `cat >> /proc/1/fd/1 2>/dev/null || true`)
}

func truncateOutput(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	headLen := maxBytes * 2 / 3
	tailLen := maxBytes - headLen
	omitted := len(s) - maxBytes
	return s[:headLen] + fmt.Sprintf("\n... [%d bytes truncated] ...\n", omitted) + s[len(s)-tailLen:]
}
