package hire

import (
	"os"
	"path/filepath"
	"testing"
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
}
