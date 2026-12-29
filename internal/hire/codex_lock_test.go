package hire

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestCodexSessionLockPathUsesCodexHomeAndMissingIsFree(t *testing.T) {
	home := t.TempDir()
	env := []string{"CODEX_HOME=" + home}
	session := "codex:01234567-89ab-cdef-0123-456789abcdef"
	if codexSessionIsLocked(t.TempDir(), "hire", session, env) {
		t.Fatal("missing lock file reported locked")
	}
	lockDir := filepath.Join(home, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(lockDir, "01234567-89ab-cdef-0123-456789abcdef.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := codexSessionLockPath(session, env); got != path {
		t.Fatalf("lock path=%q, want CODEX_HOME path %q", got, path)
	}
	ready := filepath.Join(home, "ready")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCodexLockHolderProcess$")
	cmd.Env = append(os.Environ(), "CODEX_TEST_LOCK="+path, "CODEX_TEST_READY="+ready)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for i := 0; i < 100 && !codexTestFileExists(ready); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !codexTestFileExists(ready) {
		t.Fatal("lock holder did not start")
	}
	if !codexSessionIsLocked(t.TempDir(), "hire", session, env) {
		t.Fatal("session with a competing flock reported free")
	}
}

func TestStartLocalRejectsLockedCodexResumeBeforeSplit(t *testing.T) {
	home := t.TempDir()
	codexHome := t.TempDir()
	lockDir := filepath.Join(codexHome, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	session := "codex:01234567-89ab-cdef-0123-456789abcdef"
	lockPath := filepath.Join(lockDir, "01234567-89ab-cdef-0123-456789abcdef.lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(codexHome, "ready")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCodexLockHolderProcess$")
	cmd.Env = append(os.Environ(), "CODEX_TEST_LOCK="+lockPath, "CODEX_TEST_READY="+ready)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for i := 0; i < 100 && !codexTestFileExists(ready); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !codexTestFileExists(ready) {
		t.Fatal("lock holder did not start")
	}
	splitCalls := 0
	svc := NewService(home, "/bin/agent-office", 3434, Dependencies{
		LookPath: func(string) (string, error) { return "/bin/codex", nil },
		Split:    func(context.Context, string, []string, []string) error { splitCalls++; return nil },
	})
	_, err := svc.StartLocal(context.Background(), Request{Agent: "codex", Model: "default", Role: "developer", ResumeSessionID: session}, t.TempDir(), "Codex", []string{"CODEX_HOME=" + codexHome})
	if err == nil || err.Error() != "session-open-elsewhere" || splitCalls != 0 {
		t.Fatalf("StartLocal err=%v splitCalls=%d, want blocked before split", err, splitCalls)
	}
}

func codexTestFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestCodexLockHolderProcess(t *testing.T) {
	path := os.Getenv("CODEX_TEST_LOCK")
	if path == "" {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("CODEX_TEST_READY"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		time.Sleep(time.Second)
	}
}
