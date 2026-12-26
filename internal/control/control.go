// Package control delivers prompts to locally running agent sessions.
package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/agentbin"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

const codexTimeout = 15 * time.Second

// Request identifies a tool session and the prompt to deliver.
type Request struct {
	SessionID      string
	Tool           string
	Text           string
	AfterInterrupt bool
	SessionState   string
	NeedsYouKind   string
	LastTurnEndAt  int64
}

func officeAgentStatus(req Request) string {
	switch req.SessionState {
	case "working":
		return "running"
	case "idle":
		return "idle"
	case "needs-you":
		return "needs-input"
	}
	if req.NeedsYouKind != "" {
		return "needs-input"
	}
	if req.LastTurnEndAt > 0 {
		return "idle"
	}
	return ""
}

func effectiveAgentStatus(target *paneStatus, req Request) string {
	if target.AgentStatus != "" {
		return target.AgentStatus
	}
	return officeAgentStatus(req)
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

// Interrupt sends Escape to a fresh, verified Zentty pane for a session.
func Interrupt(parent context.Context, req Request) Result {
	record, target, cli, result := findZenttyPane(parent, req)
	if !result.OK {
		return result
	}
	wantTool := zenttyToolName(req.Tool)
	if wantTool == "" {
		return Result{Reason: "unsupported-tool"}
	}
	if target.AgentTool != "" && !matchesZenttyTool(target.AgentTool, wantTool) {
		return Result{Reason: "not-in-office"}
	}
	switch effectiveAgentStatus(target, req) {
	case "idle":
		return Result{OK: true, Reason: "already-idle"}
	case "running":
	default:
		return Result{Reason: "not-running"}
	}
	if req.Tool == "codex" {
		screen, err := readCodexScreen(parent, cli, record)
		if err != nil {
			return codexScreenFailure(parent, "screen-unknown")
		}
		if parent.Err() != nil {
			return Result{Reason: "timeout"}
		}
		if ParseCodexScreen(screen).Kind != CodexScreenRunning {
			return codexScreenFailure(parent, "screen-unknown")
		}
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "pane", "send-key", "--pane-id="+record.PaneID, "--pane-token="+record.Token, "Escape")
	cmd.Env = zentty.CommandEnv(record.Socket)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "pane-unavailable"}
	}
	return Result{OK: true}
}

// SteerCodexDuringTurn appends text to Codex's live composer and submits it as
// a steer. It uses --force only after a fresh screen proves an empty composer
// and a running turn, then verifies the exact text before pressing Enter.
func SteerCodexDuringTurn(parent context.Context, sessionID, text string) Result {
	if strings.TrimSpace(text) == "" || len([]rune(text)) > 4000 {
		return Result{Reason: "bad-request"}
	}
	req := Request{SessionID: sessionID, Tool: "codex"}
	record, target, cli, result := findZenttyPane(parent, req)
	if !result.OK {
		return result
	}
	if !matchesZenttyTool(target.AgentTool, "Codex") {
		return Result{Reason: "not-in-office"}
	}
	screen, err := readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "pane-unavailable")
	}
	if parent.Err() != nil {
		return Result{Reason: "timeout"}
	}
	before := ParseCodexScreen(screen)
	if before.Kind != CodexScreenRunning || !before.ComposerEmpty {
		return codexScreenFailure(parent, "screen-changed")
	}
	text = strings.Join(strings.Fields(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")), " ")
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	send := exec.CommandContext(ctx, cli, "pane", "send", "--force", "--no-enter", "--pane-id="+record.PaneID, "--pane-token="+record.Token, "--", text)
	send.Env = zentty.CommandEnv(record.Socket)
	if err := send.Run(); err != nil {
		if ctx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "pane-unavailable"}
	}
	time.Sleep(300 * time.Millisecond)
	updatedScreen, err := readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "left-in-composer")
	}
	if parent.Err() != nil {
		return Result{Reason: "timeout"}
	}
	updated := ParseCodexScreen(updatedScreen)
	if updated.Kind != CodexScreenRunning || updated.ComposerEmpty || normalizeComposerText(updated.InputText) != normalizeComposerText(text) {
		return codexScreenFailure(parent, "left-in-composer")
	}
	enterCtx, cancelEnter := context.WithTimeout(parent, 3*time.Second)
	defer cancelEnter()
	enter := exec.CommandContext(enterCtx, cli, "pane", "send-key", "--force", "--pane-id="+record.PaneID, "--pane-token="+record.Token, "Enter")
	enter.Env = zentty.CommandEnv(record.Socket)
	if err := enter.Run(); err != nil {
		if enterCtx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "left-in-composer"}
	}
	return Result{OK: true}
}

func matchesZenttyTool(actual, expected string) bool {
	actual = strings.ToLower(strings.TrimSpace(actual))
	switch expected {
	case "Claude":
		return actual == "claude" || actual == "claude code"
	case "Codex":
		return actual == "codex" || actual == "openai codex"
	case "Antigravity":
		return actual == "antigravity" || actual == "antigravity cli"
	default:
		return false
	}
}

func zenttyToolName(tool string) string {
	switch tool {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "antigravity":
		return "Antigravity"
	default:
		return ""
	}
}

// findZenttyPane shares record validation and the fresh pane-list lookup across
// prompt delivery and interruption. It never exposes the pane token.
func findZenttyPane(parent context.Context, req Request) (zentty.PaneRecord, *paneStatus, string, Result) {
	prefix := req.Tool + ":"
	switch req.Tool {
	case "claude":
		if req.SessionID == "" || strings.ContainsAny(req.SessionID, ":/") {
			return zentty.PaneRecord{}, nil, "", Result{Reason: "bad-session"}
		}
	case "codex", "antigravity":
		if !strings.HasPrefix(req.SessionID, prefix) || strings.Contains(strings.TrimPrefix(req.SessionID, prefix), "/") || strings.TrimPrefix(req.SessionID, prefix) == "" {
			return zentty.PaneRecord{}, nil, "", Result{Reason: "bad-session"}
		}
	default:
		return zentty.PaneRecord{}, nil, "", Result{Reason: "unsupported-tool"}
	}
	record, ok, lookupErr := zentty.FindPaneRecord(config.LoadRuntime().HomeDir, req.SessionID)
	if lookupErr != nil {
		return zentty.PaneRecord{}, nil, "", Result{Reason: lookupErr.Error()}
	}
	if !ok || record.Tool != req.Tool || record.WorklaneID == "" {
		return zentty.PaneRecord{}, nil, "", Result{Reason: "not-in-office"}
	}
	cli := record.CLI
	if cli == "" {
		cli = zentty.DefaultCLIPath
	}
	if !filepath.IsAbs(cli) || filepath.Base(cli) != "zentty" {
		return zentty.PaneRecord{}, nil, "", Result{Reason: "office-unavailable"}
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "pane", "list", "--json", "--worklane-id="+record.WorklaneID)
	cmd.Env = zentty.CommandEnv(record.Socket)
	output, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return zentty.PaneRecord{}, nil, "", Result{Reason: "timeout"}
		}
		return zentty.PaneRecord{}, nil, "", Result{Reason: "pane-unavailable"}
	}
	var panes []paneStatus
	if json.Unmarshal(output, &panes) != nil {
		var envelope struct {
			Panes []paneStatus `json:"panes"`
		}
		if json.Unmarshal(output, &envelope) != nil || envelope.Panes == nil {
			return zentty.PaneRecord{}, nil, "", Result{Reason: "pane-unavailable"}
		}
		panes = envelope.Panes
	}
	for i := range panes {
		if panes[i].ID == record.PaneID {
			return record, &panes[i], cli, Result{OK: true}
		}
	}
	return zentty.PaneRecord{}, nil, "", Result{Reason: "not-in-office"}
}

func deliverCodex(ctx context.Context, req Request) Result {
	threadID, ok := strings.CutPrefix(req.SessionID, "codex:")
	if !ok || threadID == "" || strings.Contains(threadID, "/") {
		return Result{Reason: "bad-session"}
	}
	if req.AfterInterrupt {
		return deliverCodexToPane(ctx, req)
	}
	bin, err := codexPath()
	if err != nil {
		return Result{Reason: "codex-not-found"}
	}

	ctx, cancel := context.WithTimeout(ctx, codexTimeout)
	defer cancel()
	home, _ := os.UserHomeDir()
	if codexDaemonRunning(ctx, bin, home) {
		result := queueCodex(ctx, bin, home, "--remote=unix://", threadID, req.Text)
		if result.Reason == "no-rollout" {
			return deliverCodexToPane(ctx, req)
		}
		return result
	}
	cmd := exec.CommandContext(ctx, bin, "queue", "--thread="+threadID, "--message="+req.Text)
	if home != "" {
		cmd.Dir = home
	}
	// Capture diagnostics only for route selection; never return or log them because they may contain the prompt.
	var diagnostics bytes.Buffer
	cmd.Stdout = &diagnostics
	cmd.Stderr = &diagnostics
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		if isNoRolloutError(diagnostics.String()) {
			return deliverCodexToPane(ctx, req)
		}
		if isEmbeddedDaemonError(diagnostics.String()) || codexDaemonRunning(ctx, bin, home) {
			if result := queueCodex(ctx, bin, home, "--remote=unix://", threadID, req.Text); result.OK {
				return result
			} else if result.Reason == "no-rollout" {
				return deliverCodexToPane(ctx, req)
			} else {
				return result
			}
		}
		return Result{Reason: "codex-failed"}
	}
	return Result{OK: true}
}

func queueCodex(parent context.Context, bin, home, remote, threadID, text string) Result {
	ctx, cancel := context.WithTimeout(parent, codexTimeout)
	defer cancel()
	args := []string{"queue", "--thread=" + threadID, "--message=" + text}
	if remote != "" {
		args = append([]string{"--remote=unix://"}, args...)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if home != "" {
		cmd.Dir = home
	}
	var diagnostics bytes.Buffer
	cmd.Stdout = &diagnostics
	cmd.Stderr = &diagnostics
	if err := cmd.Run(); err == nil {
		return Result{OK: true}
	}
	if ctx.Err() != nil {
		return Result{Reason: "timeout"}
	}
	if isNoRolloutError(diagnostics.String()) {
		return Result{Reason: "no-rollout"}
	}
	return Result{Reason: "codex-failed"}
}

func isNoRolloutError(output string) bool {
	return strings.Contains(strings.ToLower(output), "no rollout found for thread id")
}

func isEmbeddedDaemonError(output string) bool {
	return strings.Contains(strings.ToLower(output), "cannot queue through an embedded app server while a local app-server daemon is running")
}

func codexDaemonRunning(parent context.Context, bin, home string) bool {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app-server", "daemon", "version")
	if home != "" {
		cmd.Dir = home
	}
	output, err := cmd.CombinedOutput()
	if err != nil || ctx.Err() != nil {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(string(output)))
	return strings.Contains(lower, "running") && !strings.Contains(lower, "not running")
}

func deliverCodexToPane(parent context.Context, req Request) Result {
	record, target, cli, result := findZenttyPane(parent, req)
	if !result.OK {
		return result
	}
	if target.AgentTool != "" && !matchesZenttyTool(target.AgentTool, "Codex") {
		return Result{Reason: "not-in-office"}
	}
	screen, err := readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "pane-unavailable")
	}
	if parent.Err() != nil {
		return Result{Reason: "timeout"}
	}
	state := ParseCodexScreen(screen)
	if state.Kind != CodexScreenEmptyInput || (target.AgentTool == "" && !state.CodexComposer) {
		return codexScreenFailure(parent, "screen-unknown")
	}

	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	send := exec.CommandContext(ctx, cli, "pane", "send", "--no-enter", "--pane-id="+record.PaneID, "--pane-token="+record.Token, "--", req.Text)
	send.Env = zentty.CommandEnv(record.Socket)
	if err := send.Run(); err != nil {
		if ctx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "pane-unavailable"}
	}
	time.Sleep(300 * time.Millisecond)
	updatedScreen, err := readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "pane-unavailable")
	}
	if parent.Err() != nil {
		return Result{Reason: "timeout"}
	}
	updated := ParseCodexScreen(updatedScreen)
	if updated.Kind != CodexScreenInputWithText || updated.InputText != req.Text {
		return codexScreenFailure(parent, "screen-unknown")
	}
	enterCtx, cancelEnter := context.WithTimeout(parent, 3*time.Second)
	defer cancelEnter()
	enter := exec.CommandContext(enterCtx, cli, "pane", "send-key", "--pane-id="+record.PaneID, "--pane-token="+record.Token, "Enter")
	enter.Env = zentty.CommandEnv(record.Socket)
	if err := enter.Run(); err != nil {
		if enterCtx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "pane-unavailable"}
	}
	return Result{OK: true}
}

func readCodexScreen(parent context.Context, cli string, record zentty.PaneRecord) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "pane", "read", "--json", "--pane-id="+record.PaneID, "--pane-token="+record.Token)
	cmd.Env = zentty.CommandEnv(record.Socket)
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	var screen struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(output, &screen) != nil || screen.Text == "" {
		return "", os.ErrInvalid
	}
	return screen.Text, nil
}

func codexScreenFailure(parent context.Context, fallback string) Result {
	if parent.Err() != nil {
		return Result{Reason: "timeout"}
	}
	return Result{Reason: fallback}
}

// InspectCodexMenu checks Zentty's status and then reads the current screen.
func InspectCodexMenu(parent context.Context, sessionID string, office Request) (*ScreenMenu, Result) {
	req := office
	req.SessionID, req.Tool = sessionID, "codex"
	record, target, cli, result := findZenttyPane(parent, req)
	if !result.OK {
		return nil, result
	}
	if target.AgentTool != "" && !matchesZenttyTool(target.AgentTool, "Codex") {
		return nil, Result{Reason: "not-in-office"}
	}
	if target.AgentStatus != "" && target.AgentStatus != "needs-input" {
		return nil, Result{Reason: "not-needs-input"}
	}
	if target.AgentStatus == "" && officeAgentStatus(req) == "" {
		return nil, Result{Reason: "not-needs-input"}
	}
	screen, err := readCodexScreen(parent, cli, record)
	if err != nil {
		return nil, codexScreenFailure(parent, "screen-unknown")
	}
	if parent.Err() != nil {
		return nil, Result{Reason: "timeout"}
	}
	menu := ParseCodexMenu(screen)
	if menu == nil {
		return nil, codexScreenFailure(parent, "no-menu")
	}
	return menu, Result{OK: true}
}

// AnswerCodexMenu re-reads the pane and only presses the captured key if the
// exact question and displayed safe options are still present.
func AnswerCodexMenu(parent context.Context, sessionID string, expected ScreenMenu, optionLabel string, office Request) Result {
	req := office
	req.SessionID, req.Tool = sessionID, "codex"
	record, target, cli, result := findZenttyPane(parent, req)
	if !result.OK {
		return result
	}
	if target.AgentTool != "" && !matchesZenttyTool(target.AgentTool, "Codex") {
		return Result{Reason: "not-in-office"}
	}
	screen, err := readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "screen-unknown")
	}
	if parent.Err() != nil {
		return Result{Reason: "timeout"}
	}
	current := ParseCodexMenu(screen)
	if current == nil || !sameCodexMenu(*current, expected) {
		return codexScreenFailure(parent, "screen-changed")
	}
	targetIndex := -1
	for i, option := range current.Options {
		if option.Label == optionLabel && option.Safe {
			targetIndex = i
			break
		}
	}
	if targetIndex < 0 {
		return Result{Reason: "bad-option"}
	}
	if shortcut := current.Options[targetIndex].Shortcut; shortcut != "" {
		return sendCodexMenuKey(parent, cli, record, shortcut)
	}
	selected := selectedCodexOption(current.Options)
	if selected < 0 {
		return Result{Reason: "screen-unknown"}
	}
	for steps := 0; selected != targetIndex; steps++ {
		if steps >= len(current.Options) {
			return Result{Reason: "screen-unknown"}
		}
		key := "Down"
		if targetIndex < selected {
			key = "Up"
		}
		result := sendCodexMenuKey(parent, cli, record, key)
		if !result.OK {
			return result
		}
		time.Sleep(120 * time.Millisecond)
		// A new read is required before every key. Validate the menu and the
		// movement after each arrow before continuing toward the chosen item.
		screen, err = readCodexScreen(parent, cli, record)
		if err != nil {
			return codexScreenFailure(parent, "screen-unknown")
		}
		if parent.Err() != nil {
			return Result{Reason: "timeout"}
		}
		current = ParseCodexMenu(screen)
		if current == nil || !sameCodexMenu(*current, expected) {
			return codexScreenFailure(parent, "screen-changed")
		}
		selected = selectedCodexOption(current.Options)
		if selected < 0 {
			return Result{Reason: "screen-unknown"}
		}
	}
	// The selection marker now points at the requested option, verified by the
	// fresh read above; Enter confirms it. Numeric labels only navigate/select.
	screen, err = readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "screen-unknown")
	}
	if parent.Err() != nil {
		return Result{Reason: "timeout"}
	}
	current = ParseCodexMenu(screen)
	if current == nil || !sameCodexMenu(*current, expected) || selectedCodexOption(current.Options) != targetIndex {
		return codexScreenFailure(parent, "screen-changed")
	}
	return sendCodexMenuKey(parent, cli, record, "Enter")
}

func sameCodexMenu(a, b ScreenMenu) bool {
	if a.Kind != b.Kind || a.Question != b.Question || len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		x, y := a.Options[i], b.Options[i]
		if x.Key != y.Key || x.Label != y.Label || x.Shortcut != y.Shortcut || x.Safe != y.Safe {
			return false
		}
	}
	return true
}

func selectedCodexOption(options []ScreenOption) int {
	selected := -1
	for i, option := range options {
		if option.Selected {
			if selected >= 0 {
				return -1
			}
			selected = i
		}
	}
	return selected
}

func sendCodexMenuKey(parent context.Context, cli string, record zentty.PaneRecord, key string) Result {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "pane", "send-key", "--pane-id="+record.PaneID, "--pane-token="+record.Token, key)
	cmd.Env = zentty.CommandEnv(record.Socket)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "pane-unavailable"}
	}
	return Result{OK: true}
}

type paneStatus struct {
	ID          string `json:"id"`
	AgentTool   string `json:"agentTool"`
	AgentStatus string `json:"agentStatus"`
}

func deliverAntigravity(parent context.Context, req Request) Result {
	record, target, cli, result := findZenttyPane(parent, req)
	if !result.OK {
		return result
	}
	if (target.AgentTool != "" && !matchesZenttyTool(target.AgentTool, zenttyToolName(req.Tool))) || effectiveAgentStatus(target, req) != "idle" {
		return Result{Reason: "not-idle"}
	}

	sendCtx, cancelSend := context.WithTimeout(parent, 3*time.Second)
	defer cancelSend()
	args := []string{"pane", "send"}
	if target.AgentStatus == "" {
		args = append(args, "--force")
	}
	args = append(args, "--pane-id="+record.PaneID, "--pane-token="+record.Token, "--", req.Text)
	sendCmd := exec.CommandContext(sendCtx, cli, args...)
	sendCmd.Env = zentty.CommandEnv(record.Socket)
	if output, err := sendCmd.CombinedOutput(); err != nil {
		if sendCtx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		lower := strings.ToLower(string(output))
		if strings.Contains(lower, "mid-turn") || strings.Contains(lower, "approval") || strings.Contains(lower, "decision") || strings.Contains(lower, "sign-in") {
			return Result{Reason: "not-idle"}
		}
		return Result{Reason: "pane-unavailable"}
	}
	return Result{OK: true}
}

func codexPath() (string, error) {
	if path, err := agentbin.Resolve("codex", "", os.Environ(), exec.LookPath); err == nil {
		return path, nil
	} else if errors.Is(err, agentbin.ErrInvalid) {
		return "", err
	}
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
