package hire

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func codexSessionLockPath(sessionID string, env []string) string {
	id := strings.TrimPrefix(sessionID, "codex:")
	if id == "" || strings.ContainsAny(id, "/\\\x00") {
		return ""
	}
	home := envValue(env, "CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		home = filepath.Join(userHome, ".codex")
	}
	return filepath.Join(home, "thread-writer-locks", id+".lock")
}

func codexSessionIsLocked(homeDir, op, sessionID string, env []string) bool {
	proc := "cli"
	if op == "server-hire" {
		proc = "server"
	}
	path := codexSessionLockPath(sessionID, env)
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		writeControlLog(homeDir, controlLogEntry{Proc: proc, Op: op, Result: "codex-lock-check-failed", Reason: "open-failed"})
		return false
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false
	}
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return true
	}
	writeControlLog(homeDir, controlLogEntry{Proc: proc, Op: op, Result: "codex-lock-check-failed", Reason: "lock-failed"})
	return false
}

func checkCodexResumeLock(homeDir string, req Request, env []string, op string) error {
	if req.Agent != "codex" || req.ResumeSessionID == "" {
		return nil
	}
	if codexSessionIsLocked(homeDir, op, req.ResumeSessionID, env) {
		return errors.New("session-open-elsewhere")
	}
	return nil
}
