package hire

import (
	"context"
	"errors"
	"os"
	"regexp"
	"syscall"
	"time"
)

var dismissAgentGracePeriod = 10 * time.Second
var dismissTermGracePeriod = 5 * time.Second
var dismissalPrefix = regexp.MustCompile(`(?i)^\s*(?:●\s*)?(no|cancel|deny|reject)\b`)

// RunDismiss sends the agent's native exit command, then escalates to SIGTERM
// only while the same valid hired record and child PID are still present.
func RunDismiss(ctx context.Context, cli, socket, worklaneID, paneID, homeDir string) error {
	meta := &controlLogMeta{
		homeDir:  homeDir,
		proc:     "cli",
		op:       "dismiss",
		pane:     paneID,
		worklane: worklaneID,
	}
	if !validPaneID(paneID) {
		err := errors.New("invalid-pane")
		logAnswerOutcome(meta, "invalid-pane", err)
		return err
	}
	if os.Getenv("AGENT_OFFICE_HIRED") == "1" {
		err := errors.New("hired-cannot-dismiss")
		logAnswerOutcome(meta, "hired-cannot-dismiss", err)
		return err
	}
	if paneID == os.Getenv("ZENTTY_PANE_ID") {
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
	marked, ok := setHiredPaneDismissing(homeDir, cli, socket, paneID, worklaneID, target.AgentPID, true)
	if !ok {
		outErr := errors.New("not-hired")
		logAnswerOutcome(meta, "dismiss-mark-failed", outErr)
		return outErr
	}
	undoMark := func() {
		_, _ = setHiredPaneDismissing(homeDir, cli, socket, paneID, worklaneID, marked.AgentPID, false)
	}

	screen, err := readScreen(ctx, cli, socket, worklaneID, paneID, target.Token, 80)
	if err != nil {
		undoMark()
		logAnswerOutcome(meta, "dismiss-read-screen-failed", err)
		return err
	}
	meta.hasScreen = true
	meta.screen = screen
	if prompt, hasMenu := promptForScreen(agent, screen, target.Status == "needs-input"); hasMenu {
		meta.menu = true
		cancelNumber := dismissalOption(prompt.Options)
		if cancelNumber == 0 {
			undoMark()
			outErr := errors.New("prompt-needs-option")
			logAnswerOutcome(meta, "dismiss-prompt-needs-option", outErr)
			return outErr
		}
		if _, innerMeta, innerReason, err := runAnswerWithMeta(ctx, cli, socket, worklaneID, paneID, agent, promptID(prompt), cancelNumber, "", true, true, "dismiss", homeDir); err != nil {
			undoMark()
			logAnswerOutcome(innerMeta, innerReason, err)
			return err
		}
	}
	if _, innerMeta, innerReason, err := runAnswerWithMeta(ctx, cli, socket, worklaneID, paneID, agent, "", 0, exitCommand, false, false, "dismiss", homeDir); err != nil {
		if !dismissed(ctx, cli, socket, worklaneID, paneID, marked.AgentPID) {
			undoMark()
			logAnswerOutcome(innerMeta, innerReason, err)
			return err
		}
		logAnswerOutcome(meta, "dismissed-after-send-error", nil)
		return nil
	}
	if waitDismissed(ctx, cli, socket, worklaneID, paneID, marked.AgentPID, dismissAgentGracePeriod) {
		logAnswerOutcome(meta, "dismissed", nil)
		return nil
	}

	// Revalidate the private record, pane and exact child PID immediately before
	// signalling, so a stale or replaced PID is never used.
	current, valid := readValidHiredRecord(homeDir, cli, socket, paneID, worklaneID)
	if !valid || current.AgentPID != marked.AgentPID || !processIsAlive(current.AgentPID) {
		if waitDismissed(ctx, cli, socket, worklaneID, paneID, marked.AgentPID, dismissTermGracePeriod) {
			logAnswerOutcome(meta, "dismissed", nil)
			return nil
		}
		outErr := errors.New("dismiss-failed")
		logAnswerOutcome(meta, "dismiss-stale-or-dead", outErr)
		return outErr
	}
	if err := syscall.Kill(current.AgentPID, syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		outErr := errors.New("dismiss-failed")
		logAnswerOutcome(meta, "dismiss-sigterm-failed", outErr)
		return outErr
	}
	if waitDismissed(ctx, cli, socket, worklaneID, paneID, marked.AgentPID, dismissTermGracePeriod) {
		logAnswerOutcome(meta, "dismissed-sigterm", nil)
		return nil
	}
	outErr := errors.New("dismiss-failed")
	logAnswerOutcome(meta, "dismiss-sigterm-timeout", outErr)
	return outErr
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
		if err != nil && err.Error() == "pane-exited" || err == nil && pane.Status == "exited" {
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
