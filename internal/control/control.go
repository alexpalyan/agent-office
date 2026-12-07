// Package control delivers prompts to locally running agent sessions.
package control

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const codexTimeout = 15 * time.Second

// Request identifies a tool session and the prompt to deliver.
type Request struct {
	SessionID string
	Tool      string
	Text      string
}

// Result reports whether delivery was accepted by the tool.
type Result struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// Deliver sends a prompt to a supported local tool session.
func Deliver(ctx context.Context, req Request) Result {
	if req.Tool != "codex" {
		return Result{Reason: "unsupported-tool"}
	}
	threadID, ok := strings.CutPrefix(req.SessionID, "codex:")
	if !ok || threadID == "" || strings.Contains(threadID, "/") {
		return Result{Reason: "bad-session"}
	}
	bin, err := codexPath()
	if err != nil {
		return Result{Reason: "codex-not-found"}
	}

	ctx, cancel := context.WithTimeout(ctx, codexTimeout)
	defer cancel()
	home, _ := os.UserHomeDir()
	cmd := exec.CommandContext(ctx, bin, "queue", "--thread", threadID, "--message", req.Text)
	if home != "" {
		cmd.Dir = home
	}
	// Capture output only to discard it: CLI diagnostics may contain the prompt.
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "codex-failed"}
	}
	return Result{OK: true}
}

func codexPath() (string, error) {
	if path, err := exec.LookPath("codex"); err == nil {
		return path, nil
	}
	for _, path := range []string{"/opt/homebrew/bin/codex", "/usr/local/bin/codex"} {
		if st, err := os.Stat(path); err == nil && !st.IsDir() && st.Mode()&0111 != 0 {
			return filepath.Clean(path), nil
		}
	}
	return "", exec.ErrNotFound
}
