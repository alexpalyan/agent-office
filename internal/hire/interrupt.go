package hire

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/transcript"
)

func RunInterrupt(ctx context.Context, cli, socket, worklaneID, paneID string, timeout time.Duration, homeDir string) (interruptResult, error) {
	return runInterrupt(ctx, cli, socket, worklaneID, paneID, timeout, homeDir)
}

func runInterrupt(ctx context.Context, cli, socket, worklaneID, paneID string, timeout time.Duration, homeDir string) (interruptResult, error) {
	meta := &controlLogMeta{homeDir: homeDir, proc: "cli", op: "interrupt", pane: paneID, worklane: worklaneID}
	ctx = withControlLogMeta(ctx, meta)
	finish := func(reason string, err error) (interruptResult, error) {
		logAnswerOutcome(meta, reason, err)
		return interruptResult{}, err
	}
	if !validPaneID(paneID) {
		return finish("invalid-pane", errors.New("invalid-pane"))
	}
	if os.Getenv("ZENTTY_PANE_ID") == paneID {
		return finish("own-pane", errors.New("own-pane"))
	}
	p, err := readTargetWithHired(ctx, cli, socket, worklaneID, paneID, homeDir)
	if p.HasRawTarget {
		meta.hasTarget, meta.target, meta.redactToken = true, p, p.Token
	}
	if err != nil {
		if err.Error() == "no-agent" && homeDir != "" && !knownPaneRecord(homeDir, paneID, worklaneID) {
			return finish("unknown-pane", errors.New("unknown-pane"))
		}
		return finish(err.Error(), err)
	}
	if homeDir != "" && !knownPaneRecord(homeDir, paneID, worklaneID) {
		return finish("unknown-pane", errors.New("unknown-pane"))
	}
	if os.Getenv("AGENT_OFFICE_HIRED") == "1" {
		return finish("hired-cannot-answer", errors.New("hired-cannot-answer"))
	}
	meta.agent = normalizeAgent(p.Agent)
	screen, err := readScreen(ctx, cli, socket, worklaneID, paneID, p.Token, 80)
	if err != nil {
		return finish("read-screen-failed", err)
	}
	meta.hasScreen, meta.screen = true, screen
	state := p.Status
	if p.HiredRecord {
		state = resolveHiredAgentState(&p, screen)
		meta.stateSource, meta.target = p.StateSource, p
	} else if normalizeAgent(p.Agent) == "claude" {
		resolveClaudeState(&p, screen)
		state, meta.stateSource, meta.target = p.Status, p.StateSource, p
	} else if normalizeAgent(p.Agent) == "codex" && control.ParseCodexScreen(screen).Kind == control.CodexScreenRunning {
		state, meta.stateSource = "running", "screen"
	}
	if p.Status == "exited" || p.HiredRecord && state == "exited" {
		return finish("pane-exited", errors.New("pane-exited"))
	}
	if state == "idle" {
		logAnswerOutcome(meta, "interrupt-idle", nil)
		return interruptResult{Status: "idle"}, nil
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	interruptAt := time.Now().UTC()
	if err := sendKey(ctx, cli, socket, worklaneID, paneID, p.Token, "Escape", true); err != nil {
		return finish(err.Error(), err)
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		latest, readErr := readScreen(deadline, cli, socket, worklaneID, paneID, p.Token, 80)
		if readErr == nil {
			meta.screen = latest
			if interruptTurnEndedAfter(&p, latest, homeDir, interruptAt) {
				logAnswerOutcome(meta, "interrupted", nil)
				return interruptResult{Status: "interrupted", PaneID: paneID}, nil
			}
		}
		if deadline.Err() != nil {
			break
		}
		sleepWaitBackoff(deadline, 100*time.Millisecond)
	}
	return finish("interrupt-timeout", &ScreenError{Reason: "interrupt-timeout", Screen: meta.screen})
}

func interruptTurnEnded(p *targetPane, screen, homeDir string) bool {
	return interruptTurnEndedAfter(p, screen, homeDir, time.Time{})
}

func interruptTurnEndedAfter(p *targetPane, screen, homeDir string, after time.Time) bool {
	if p == nil {
		return false
	}
	switch normalizeAgent(p.Agent) {
	case "codex":
		if p.CodexTranscriptPath == "" && p.SessionID != "" {
			p.CodexTranscriptPath, _ = codexTranscriptPath(p.SessionID)
		}
		if p.CodexTranscriptPath != "" {
			if state, known := transcript.CodexTurnStateAfter(p.CodexTranscriptPath, []string{filepath.Dir(p.CodexTranscriptPath)}, p.LastAnswerAt); known && state == "idle" {
				return true
			}
		}
		parsed := control.ParseCodexScreen(screen)
		if parsed.Kind == control.CodexScreenInterrupted {
			return true
		}
		return parsed.Kind == control.CodexScreenEmptyInput
	case "claude":
		path, roots := claudeTranscriptPath(*p)
		return path != "" && transcript.ClaudeLastTurnEndedAfter(path, roots, after)
	case "gemini":
		state, _, known := geminiTranscriptSnapshot(p.TranscriptPath, screen, time.Now().UTC(), p.LastAnswerAt)
		return known && state == geminiIdle
	case "agy":
		if p.SessionID == "" {
			p.SessionID = sessionForPane(p.ID)
		}
		home := homeDir
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		path := agyTranscriptPath(p.SessionID, home)
		state, _, known := transcript.AgyTurnState(path, home, p.LastAnswerAt)
		return known && state == "idle"
	}
	return false
}
