// Package control delivers prompts to locally running agent sessions.
package control

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/zentty"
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
	switch req.Tool {
	case "codex":
		return deliverCodex(ctx, req)
	case "antigravity":
		return deliverAntigravity(ctx, req)
	default:
		return Result{Reason: "unsupported-tool"}
	}
}

func deliverCodex(ctx context.Context, req Request) Result {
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
	cmd := exec.CommandContext(ctx, bin, "queue", "--thread="+threadID, "--message="+req.Text)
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

type paneStatus struct {
	ID          string `json:"id"`
	AgentTool   string `json:"agentTool"`
	AgentStatus string `json:"agentStatus"`
}

func deliverAntigravity(parent context.Context, req Request) Result {
	if !strings.HasPrefix(req.SessionID, "antigravity:") || strings.Contains(req.SessionID, "/") {
		return Result{Reason: "bad-session"}
	}
	record, ok := zentty.FindPaneRecord(config.LoadRuntime().HomeDir, req.SessionID)
	if !ok || record.Tool != "antigravity" || record.WorklaneID == "" {
		return Result{Reason: "not-in-zentty"}
	}
	cli := record.CLI
	if cli == "" {
		cli = zentty.DefaultCLIPath
	}
	if !filepath.IsAbs(cli) || filepath.Base(cli) != "zentty" {
		return Result{Reason: "zentty-unavailable"}
	}

	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	listCmd := exec.CommandContext(ctx, cli, "pane", "list", "--json", "--worklane-id="+record.WorklaneID)
	listCmd.Env = zentty.CommandEnv(record.Socket)
	output, err := listCmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "zentty-failed"}
	}
	var panes []paneStatus
	if json.Unmarshal(output, &panes) != nil {
		var envelope struct {
			Panes []paneStatus `json:"panes"`
		}
		if json.Unmarshal(output, &envelope) != nil || envelope.Panes == nil {
			return Result{Reason: "zentty-failed"}
		}
		panes = envelope.Panes
	}
	var target *paneStatus
	for i := range panes {
		if panes[i].ID == record.PaneID {
			target = &panes[i]
			break
		}
	}
	if target == nil {
		return Result{Reason: "not-in-zentty"}
	}
	if !strings.EqualFold(strings.TrimSpace(target.AgentTool), "Antigravity") || target.AgentStatus != "idle" {
		return Result{Reason: "not-idle"}
	}

	sendCtx, cancelSend := context.WithTimeout(parent, 3*time.Second)
	defer cancelSend()
	sendCmd := exec.CommandContext(sendCtx, cli, "pane", "send", "--pane-id="+record.PaneID, "--pane-token="+record.Token, "--", req.Text)
	sendCmd.Env = zentty.CommandEnv(record.Socket)
	if output, err := sendCmd.CombinedOutput(); err != nil {
		if sendCtx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		lower := strings.ToLower(string(output))
		if strings.Contains(lower, "mid-turn") || strings.Contains(lower, "approval") || strings.Contains(lower, "decision") || strings.Contains(lower, "sign-in") {
			return Result{Reason: "not-idle"}
		}
		return Result{Reason: "zentty-failed"}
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
