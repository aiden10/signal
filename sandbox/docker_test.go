package sandbox

import (
	"context"
	"strings"
	"testing"
)

func TestResolvePath(t *testing.T) {
	s := NewDockerSandbox(Config{WorkspaceDir: "/workspace"})

	tests := []struct {
		in   string
		want string
	}{
		{"", "/workspace"},
		{".", "/workspace"},
		{"app/main.py", "/workspace/app/main.py"},
		{"/tmp/output.txt", "/tmp/output.txt"},
		{"sub/../file.txt", "/workspace/file.txt"},
	}

	for _, tc := range tests {
		if got := s.ResolvePath(tc.in); got != tc.want {
			t.Errorf("ResolvePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRunCommandAndTruncate(t *testing.T) {
	s := NewDockerSandbox(Config{
		ContainerName:  "test-box",
		MaxDiskMB:      500,
		MaxOutputBytes: 40,
	})

	var calls [][]string
	s.runCmd = func(ctx context.Context, stdin string, name string, args ...string) (execOutput, error) {
		calls = append(calls, append([]string{name}, args...))
		// First call is disk quota check
		if len(calls) == 1 {
			return execOutput{stdout: "12\n"}, nil
		}
		return execOutput{
			stdout:   strings.Repeat("a", 100),
			stderr:   "",
			exitCode: 0,
		}, nil
	}

	res, err := s.RunCommand(context.Background(), "echo hello", "sub", 15)
	if err != nil {
		t.Fatalf("RunCommand failed: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exitCode = %d, want 0", res.ExitCode)
	}
	if !strings.Contains(res.Stdout, "truncated") {
		t.Errorf("expected truncated stdout, got %q", res.Stdout)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	gotArgs := strings.Join(calls[1], " ")
	if !strings.Contains(gotArgs, "docker exec -w /workspace/sub test-box bash -lc echo hello") {
		t.Errorf("unexpected docker args: %s", gotArgs)
	}
}

func TestDiskQuotaBlocksWritesAndAllowsCleanup(t *testing.T) {
	s := NewDockerSandbox(Config{
		ContainerName: "test-box",
		MaxDiskMB:     100,
	})

	s.runCmd = func(ctx context.Context, stdin string, name string, args ...string) (execOutput, error) {
		// Disk check returns 150 MB (> 100 MB limit)
		if len(args) >= 4 && strings.Contains(strings.Join(args, " "), "du -sm") {
			return execOutput{stdout: "150\n"}, nil
		}
		return execOutput{stdout: "cleaned\n", exitCode: 0}, nil
	}

	if err := s.WriteFile(context.Background(), "a.txt", "hello", false); err == nil {
		t.Fatal("WriteFile should fail when disk quota is exceeded")
	}

	if _, err := s.RunCommand(context.Background(), "python3 big.py", "", 10); err == nil {
		t.Fatal("RunCommand should fail for non-cleanup command when disk quota is exceeded")
	}

	res, err := s.RunCommand(context.Background(), "rm -rf /workspace/bigfile", "", 10)
	if err != nil {
		t.Fatalf("cleanup command should be allowed when disk quota is exceeded: %v", err)
	}
	if strings.TrimSpace(res.Stdout) != "cleaned" {
		t.Errorf("stdout = %q, want cleaned", res.Stdout)
	}
}

func TestWriteFilePipesStdin(t *testing.T) {
	s := NewDockerSandbox(Config{
		ContainerName: "test-box",
		MaxDiskMB:     -1, // disable quota check for this unit test
	})

	var gotStdin string
	var gotArgs []string
	s.runCmd = func(ctx context.Context, stdin string, name string, args ...string) (execOutput, error) {
		gotStdin = stdin
		gotArgs = args
		return execOutput{exitCode: 0}, nil
	}

	content := "line 1\n'quoted' \"double\" $VAR\n"
	if err := s.WriteFile(context.Background(), "notes.txt", content, false); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if gotStdin != content {
		t.Errorf("stdin = %q, want %q", gotStdin, content)
	}
	if gotArgs[len(gotArgs)-1] != "/workspace/notes.txt" {
		t.Errorf("target path = %q, want /workspace/notes.txt", gotArgs[len(gotArgs)-1])
	}
}

func TestStatusParsesInspectAndDisk(t *testing.T) {
	s := NewDockerSandbox(Config{
		ContainerName: "test-box",
		MaxDiskMB:     2048,
	})

	callCount := 0
	s.runCmd = func(ctx context.Context, stdin string, name string, args ...string) (execOutput, error) {
		callCount++
		if callCount == 1 {
			return execOutput{stdout: "true|1073741824|1000000000\n"}, nil
		}
		return execOutput{stdout: "42\n"}, nil
	}

	status, err := s.Status(context.Background())
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if !status.Running {
		t.Errorf("Running = false, want true")
	}
	if status.MemoryLimit != "1024 MB" {
		t.Errorf("MemoryLimit = %q, want 1024 MB", status.MemoryLimit)
	}
	if status.CPULimit != "1.00 cores" {
		t.Errorf("CPULimit = %q, want 1.00 cores", status.CPULimit)
	}
	if status.DiskUsedMB != 42 {
		t.Errorf("DiskUsedMB = %d, want 42", status.DiskUsedMB)
	}
}

func TestReadBinaryFile(t *testing.T) {
	s := NewDockerSandbox(Config{ContainerName: "test-box"})
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

	var gotArgs []string
	s.runCmd = func(ctx context.Context, stdin string, name string, args ...string) (execOutput, error) {
		gotArgs = args
		return execOutput{stdoutBytes: pngBytes, exitCode: 0}, nil
	}

	got, err := s.ReadBinaryFile(context.Background(), "charts/out.png", 1024)
	if err != nil {
		t.Fatalf("ReadBinaryFile failed: %v", err)
	}
	if string(got) != string(pngBytes) {
		t.Errorf("bytes = %v, want %v", got, pngBytes)
	}
	if len(gotArgs) < 2 || gotArgs[len(gotArgs)-2] != "/workspace/charts/out.png" {
		t.Errorf("unexpected args: %#v", gotArgs)
	}
}
