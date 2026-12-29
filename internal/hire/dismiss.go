package hire

import (
	"context"
	"errors"
	"os"
	"regexp"
	"syscall"
	"time"

	"github.com/alexpalyan/agent-office/internal/control"
)

var dismissAgentGracePeriod = 10 * time.Second
var dismissTermGracePeriod = 5 * time.Second
var dismissalPrefix = regexp.MustCompile(`(?i)^\s*(?:●\s*)?(no|cancel|deny|reject)\b`)

// RunDismiss sends the agent's native exit command, then escalates to SIGTERM
// only while the same valid hired record and child PID are still present.
func RunDismiss(ctx context.Context, cli, socket, worklaneID, paneID, homeDir string) error {
	return runDismiss(ctx, cli, socket, worklaneID, paneID, homeDir, true, "cli", "dismiss")
}

func runDismiss(ctx context.Context, cli, socket, worklaneID, paneID, homeDir string, enforceCaller bool, proc, op string) error {
	meta := &controlLogMeta{
		homeDir:  homeDir,
		proc:     proc,
		op:       op,
		pane:     paneID,
		worklane: worklaneID,
	}
	ctx = withControlLogMeta(ctx, meta)
	if !validPaneID(paneID) {
		err := errors.New("invalid-pane")
		logAnswerOutcome(meta, "invalid-pane", err)
		return err
	}
	if enforceCaller && os.Getenv("AGENT_OFFICE_HIRED") == "1" {
		err := errors.New("hired-cannot-dismiss")
		logAnswerOutcome(meta, "hired-cannot-dismiss", err)
		return err
	}
	if enforceCaller && paneID == os.Getenv("ZENTTY_PANE_ID") {
		err := errors.New("own-pane")
		logAnswerOutcome(meta, "own-pane", err)
		return err
	}
	target, err := readTargetWithHired(ctx, cli, socket, worklaneID, paneID, homeDir)
	if target.HasRawTarget {
		meta.hasTarget = true
		meta.target = target
		meta.redactToken = target.Token
	}
	if err != nil {
		switch err.Error() {
		case "pane-id-incomplete", "ambiguous-pane", "unknown-pane", "pane-not-in-worklane", "pane-exited":
			logAnswerOutcome(meta, "dismiss-"+err.Error(), err)
			return err
		}
	}
	if err != nil || !target.HiredRecord || target.AgentPID <= 1 {
		outErr := errors.New("not-hired")
		logAnswerOutcome(meta, "dismiss-not-hired", outErr)
		return outErr
	}
	agent := normalizeAgent(target.Agent)
	meta.agent = agent
	exitCommand := agentExitCommand(agent)
	if exitCommand == "" {
		outErr := errors.New("not-hired")
		logAnswerOutcome(meta, "dismiss-no-exit-command", outErr)
		return outErr
	}
	marked, ok := setHiredPaneDismissing(homeDir, cli, socket, paneID, worklaneID, target.AgentPID, true, proc, op)
	if !ok {
		outErr := errors.New("not-hired")
		logAnswerOutcome(meta, "dismiss-mark-failed", outErr)
		return outErr
	}
	undoMark := func() {
		_, _ = setHiredPaneDismissing(homeDir, cli, socket, paneID, worklaneID, marked.AgentPID, false, proc, op)
	}

	screen, err := readScreen(ctx, cli, socket, worklaneID, paneID, target.Token, 80)
	if err != nil {
		undoMark()
		logAnswerOutcome(meta, "dismiss-read-screen-failed", err)
		return err
	}
	meta.hasScreen = true
	meta.screen = screen
	if agent == "gemini" {
		if _, trustMenu := parseGeminiTrustMenu(screen); trustMenu {
			if killErr := signalDismissedAgent(ctx, cli, socket, worklaneID, paneID, homeDir, marked.AgentPID); killErr == nil {
				logAnswerOutcome(meta, "dismissed-trust-menu-sigterm", nil)
				return nil
			} else {
				undoMark()
				logAnswerOutcome(meta, killErr.Error(), killErr)
				return killErr
			}
		}
	}
	if target.HiredRecord {
		state := resolveHiredAgentState(&target, screen)
		meta.stateSource = target.StateSource
		meta.target = target
		if target.StateSource == "process" && state == "exited" {
			logAnswerOutcome(meta, "dismiss-already-exited", nil)
			return nil
		}
		if agent == "gemini" && state == "idle" && target.RawAgentStatus == "needs-input" {
			_ = resetGeminiNeedsInput(ctx, cli, socket, worklaneID, paneID, target, screen, homeDir)
			target.Status = "idle"
		}
	} else if agent == "claude" {
		resolveClaudeState(&target, screen)
		meta.stateSource = target.StateSource
		meta.target = target
	}
	if prompt, hasMenu := promptForScreen(agent, screen, target.Status == "needs-input"); hasMenu {
		meta.menu = true
		codexLock := agent == "codex" && control.ParseCodexScreen(screen).Kind == control.CodexScreenSessionLocked
		if codexLock {
			if err := sendKey(ctx, cli, socket, worklaneID, paneID, target.Token, "q", true); err != nil {
				undoMark()
				logAnswerOutcome(meta, "dismiss-codex-lock-quit-failed", err)
				return err
			}
			if waitDismissed(ctx, cli, socket, worklaneID, paneID, marked.AgentPID, dismissAgentGracePeriod) {
				logAnswerOutcome(meta, dismissSuccessReason(meta, "dismissed-codex-lock"), nil)
				return nil
			}
			if err := signalDismissedAgent(ctx, cli, socket, worklaneID, paneID, homeDir, marked.AgentPID); err != nil {
				undoMark()
				logAnswerOutcome(meta, err.Error(), err)
				return err
			}
			logAnswerOutcome(meta, dismissSuccessReason(meta, "dismissed-codex-lock-sigterm"), nil)
			return nil
		}
		if isCodexTrustPrompt(agent, prompt) {
			if err := sendKey(ctx, cli, socket, worklaneID, paneID, target.Token, "C-c", true); err != nil {
				undoMark()
				logAnswerOutcome(meta, "dismiss-codex-trust-quit-failed", err)
				return err
			}
			if waitDismissed(ctx, cli, socket, worklaneID, paneID, marked.AgentPID, dismissAgentGracePeriod) {
				logAnswerOutcome(meta, "dismissed-codex-trust-ctrl-c", nil)
				return nil
			}
			if err := signalDismissedAgent(ctx, cli, socket, worklaneID, paneID, homeDir, marked.AgentPID); err != nil {
				undoMark()
				logAnswerOutcome(meta, err.Error(), err)
				return err
			}
			logAnswerOutcome(meta, "dismissed-codex-trust-ctrl-c-sigterm", nil)
			return nil
		}
		cancelNumber := dismissalOption(prompt.Options)
		if cancelNumber == 0 {
			undoMark()
			outErr := errors.New("prompt-needs-option")
			logAnswerOutcome(meta, "dismiss-prompt-needs-option", outErr)
			return outErr
		}
		if _, innerMeta, innerReason, err := runAnswerWithMeta(ctx, cli, socket, worklaneID, paneID, agent, promptID(prompt), cancelNumber, "", true, true, "dismiss", homeDir); err != nil {
			meta.stateSource = innerMeta.stateSource
			undoMark()
			logAnswerOutcome(innerMeta, innerReason, err)
			return err
		}
	}
	if _, innerMeta, innerReason, err := runAnswerWithMeta(ctx, cli, socket, worklaneID, paneID, agent, "", 0, exitCommand, false, false, "dismiss", homeDir); err != nil {
		meta.stateSource = innerMeta.stateSource
		if err.Error() == "agent-busy" || err.Error() == "pane-unavailable" {
			if killErr := signalDismissedAgent(ctx, cli, socket, worklaneID, paneID, homeDir, marked.AgentPID); killErr == nil {
				logAnswerOutcome(meta, dismissSuccessReason(meta, "dismissed-sigterm-after-busy"), nil)
				return nil
			}
		}
		if !dismissed(ctx, cli, socket, worklaneID, paneID, marked.AgentPID) {
			undoMark()
			logAnswerOutcome(innerMeta, innerReason, err)
			return err
		}
		logAnswerOutcome(meta, dismissSuccessReason(meta, "dismissed-after-send-error"), nil)
		return nil
	}
	if waitDismissed(ctx, cli, socket, worklaneID, paneID, marked.AgentPID, dismissAgentGracePeriod) {
		logAnswerOutcome(meta, dismissSuccessReason(meta, "dismissed"), nil)
		return nil
	}

	if err := signalDismissedAgent(ctx, cli, socket, worklaneID, paneID, homeDir, marked.AgentPID); err != nil {
		logAnswerOutcome(meta, err.Error(), err)
		return err
	}
	logAnswerOutcome(meta, dismissSuccessReason(meta, "dismissed-sigterm"), nil)
	return nil
}

func dismissSuccessReason(meta *controlLogMeta, cliReason string) string {
	if meta != nil && meta.proc == "server" {
		return "server-dismissed"
	}
	return cliReason
}

func signalDismissedAgent(ctx context.Context, cli, socket, worklaneID, paneID, homeDir string, expectedPID int) error {
	proc, op := "cli", "dismiss"
	if meta := controlLogMetaFromContext(ctx); meta != nil {
		proc, op = meta.proc, meta.op
	}
	current, valid := readValidHiredRecordBy(homeDir, cli, socket, paneID, worklaneID, proc, op)
	if !valid || current.AgentPID != expectedPID || !processIsAlive(current.AgentPID) {
		if waitDismissed(ctx, cli, socket, worklaneID, paneID, expectedPID, dismissTermGracePeriod) {
			return nil
		}
		return errors.New("dismiss-stale-or-dead")
	}
	if err := syscall.Kill(current.AgentPID, syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return errors.New("dismiss-sigterm-failed")
	}
	if waitDismissed(ctx, cli, socket, worklaneID, paneID, expectedPID, dismissTermGracePeriod) {
		return nil
	}
	return errors.New("dismiss-sigterm-timeout")
}

func dismissalOption(options []WaitOption) int {
	selected := 0
	for _, option := range options {
		if dismissalPrefix.MatchString(option.Label) {
			if selected != 0 {
				return 0
			}
			selected = option.N
		}
	}
	return selected
}

func waitDismissed(ctx context.Context, cli, socket, worklaneID, paneID string, agentPID int, timeout time.Duration) bool {
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		if !processIsAlive(agentPID) {
			return true
		}
		pane, err := readTarget(deadline, cli, socket, worklaneID, paneID)
		if err != nil && (err.Error() == "pane-exited" || err.Error() == "unknown-pane") || err == nil && pane.Status == "exited" {
			return true
		}
		if deadline.Err() != nil {
			return false
		}
		sleepWaitBackoff(deadline, 100*time.Millisecond)
	}
}

func dismissed(ctx context.Context, cli, socket, worklaneID, paneID string, agentPID int) bool {
	return waitDismissed(ctx, cli, socket, worklaneID, paneID, agentPID, 100*time.Millisecond)
}
