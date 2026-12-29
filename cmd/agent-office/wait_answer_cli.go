package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hire"
)

func writeJSON(v any) { _ = json.NewEncoder(os.Stdout).Encode(v) }

const waitCLIHelpText = `Usage: agent-office wait <paneId> [options]

Wait for an agent pane to become idle, request input, or exit.
Get the full paneId from ` + "`agent-office hired`" + `.

Options:
  --for STATES       Comma-separated idle,waiting,exited,question (default: idle,waiting,exited)
  --timeout DURATION Maximum wait (default: 30m)
  --tail LINES       Screen lines to include (default: 40)
  -h, --help         Show this help

Output JSON examples:
  {"event":"waiting","paneId":"pn_…","promptId":"…","question":"…","command":"…","options":[]}
  {"event":"question","blocking":false,"questionId":"…","title":"…","options":["…"],"turnRunning":true}
  {"event":"timeout","paneId":"pn_…"}
Exit codes: 0 event received; 1 error; 2 timeout.
Error reasons include invalid-pane, pane-id-incomplete, ambiguous-pane,
unknown-pane, pane-not-in-worklane, own-pane, no-agent, pane-exited, and
pane-unavailable. Waiting prompts include Codex session lock screens with
retry, fork, and exit options. A pane-id-incomplete error includes the full paneId.
`

const dismissCLIHelpText = `Usage: agent-office dismiss <paneId>

Dismiss an agent hired by Agent Office in this Worklane. Permission menus are
cancelled first; the agent receives its normal exit command, then SIGTERM if needed.
Get the full paneId from ` + "`agent-office hired`" + `.

Output JSON: {"status":"dismissed","paneId":"pn_…"}
Exit codes: 0 dismissed; 1 error.
Error reasons include invalid-pane, pane-id-incomplete, ambiguous-pane,
unknown-pane, pane-not-in-worklane, pane-exited, own-pane,
hired-cannot-dismiss, not-hired, prompt-needs-option, session-open-elsewhere,
agent-busy, and dismiss-failed. A Codex session lock screen is dismissed with
its exit option. A pane-id-incomplete error includes the full paneId.
`

const answerCLIHelpText = `Usage: agent-office answer <paneId> --prompt <promptId> <n> [text]
       agent-office answer <paneId> --question <questionId> <n> [text]
       agent-office answer <paneId> -- <text>

Choose a displayed option, optionally with text when that option accepts it,
or send a message to an idle agent.
Get the full paneId from ` + "`agent-office hired`" + `.

Options:
  --prompt ID N [TEXT]  Answer option N for the current prompt ID
  --question ID N [TEXT] Answer an open Codex non-blocking question
  -- TEXT               Send a message to an idle agent
  --interrupt           Interrupt the current turn before sending text
  --timeout DURATION    Interrupt wait limit (default: 20s)
  -h, --help            Show this help

Output JSON examples:
  {"status":"answered","paneId":"pn_…"}
  {"status":"error","reason":"prompt-changed"}
Exit codes: 0 success; 1 error; 2 timeout (wait command).
Error reasons include invalid-pane, pane-id-incomplete, ambiguous-pane,
unknown-pane, pane-not-in-worklane, own-pane, no-agent, hired-cannot-answer,
pane-exited, prompt-changed, prompt-needs-option, option-takes-no-text,
bad-option, screen-unknown, empty-text, question-closed, question-not-opened,
question-not-answered, agent-busy, composer-not-empty, agent-not-started,
prompt-not-answered, session-open-elsewhere, and pane-unavailable. A Codex session
lock screen accepts --prompt choices for retry, fork, and exit. A pane-id-incomplete
error includes the full paneId.
Escape stops an agent's turn, but background processes it started can keep running.
`

const hiredCLIHelpText = `Usage: agent-office hired

List agents hired by Agent Office in the current Worklane.
Use the full paneId from this list with wait, answer, or dismiss.

Output JSON: an array containing paneId, agent, title, state, startedAt, and
resumeFailed. Codex agents also include questions while an async question is
open. resumeFailed is true when the resumed session did not match the requested
session ID.
`

const interruptCLIHelpText = `Usage: agent-office interrupt <paneId> [--timeout duration]

Send one Escape to a running or waiting agent and wait for its turn to end.
Escape does not stop background processes the agent started.
Get the full paneId from ` + "`agent-office hired`" + `.

Output JSON: {"status":"interrupted","paneId":"pn_…"}
Exit codes: 0 interrupted or already idle; 1 error.
`

func helpFlagRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

func interactionErrorPayload(err error) map[string]any {
	payload := map[string]any{"status": "error", "reason": err.Error()}
	var paneErr *hire.PaneResolutionError
	if errors.As(err, &paneErr) && paneErr.FullPaneID != "" {
		payload["paneId"] = paneErr.FullPaneID
	}
	var withScreen interface{ ScreenText() string }
	if errors.As(err, &withScreen) {
		payload["screen"] = withScreen.ScreenText()
	}
	return payload
}
func interactionError(err error) {
	writeJSON(interactionErrorPayload(err))
	os.Exit(1)
}
func localCommandContext() (string, string, string, string, string, error) {
	if err := setClientPaneSource(config.LoadRuntime().HomeDir); err != nil {
		return "", "", "", "", "", err
	}
	pane, token, wl, socket := os.Getenv("ZENTTY_PANE_ID"), os.Getenv("ZENTTY_PANE_TOKEN"), os.Getenv("ZENTTY_WORKLANE_ID"), os.Getenv("ZENTTY_INSTANCE_SOCKET")
	if err := hire.ValidateLocalIdentity(pane, token, wl, socket); err != nil {
		return "", "", "", "", "", err
	}
	cli, err := exec.LookPath("zentty")
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("office-unavailable")
	}
	return pane, token, wl, socket, cli, nil
}
func runWaitCLI(args []string) {
	if helpFlagRequested(args) {
		fmt.Print(waitCLIHelpText)
		return
	}
	if len(args) < 1 {
		interactionError(fmt.Errorf("usage: wait <paneId> [--for states] [--timeout duration] [--tail lines]"))
	}
	pane := args[0]
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	states := fs.String("for", "idle,waiting,exited", "")
	timeout := fs.Duration("timeout", 30*time.Minute, "")
	tail := fs.Int("tail", 40, "")
	if fs.Parse(args[1:]) != nil {
		interactionError(fmt.Errorf("invalid-arguments"))
	}
	allowed := map[string]bool{}
	for _, s := range strings.Split(*states, ",") {
		s = strings.TrimSpace(s)
		if s == "idle" || s == "waiting" || s == "exited" || s == "question" {
			allowed[s] = true
		} else {
			interactionError(fmt.Errorf("invalid-state"))
		}
	}
	if len(allowed) == 0 {
		interactionError(fmt.Errorf("invalid-state"))
	}
	caller, _, wl, socket, cli, err := localCommandContext()
	if err != nil {
		interactionError(err)
	}
	if pane == caller {
		interactionError(fmt.Errorf("own-pane"))
	}
	ctx := context.Background()
	emitted := false
	emit := func(r hire.WaitResult) error {
		if r.Event != "timeout" && !allowed[r.Event] {
			return hire.ErrWaitContinue
		}
		writeJSON(r)
		emitted = true
		return nil
	}
	if allowed["question"] {
		err = hire.RunWaitWithQuestions(ctx, cli, socket, wl, pane, *tail, *timeout, emit, config.LoadRuntime().HomeDir)
	} else {
		err = hire.RunWait(ctx, cli, socket, wl, pane, *tail, *timeout, emit, config.LoadRuntime().HomeDir)
	}
	if emitted && (err == context.DeadlineExceeded || err == nil) {
		if err == context.DeadlineExceeded {
			os.Exit(2)
		}
		return
	}
	if err != nil {
		if err == context.DeadlineExceeded {
			writeJSON(map[string]any{"event": "timeout", "paneId": pane, "ts": time.Now().UTC().Format(time.RFC3339Nano)})
			os.Exit(2)
		}
		interactionError(err)
	}
}
func runAnswerCLI(args []string) {
	if helpFlagRequested(args) {
		fmt.Print(answerCLIHelpText)
		return
	}
	if len(args) < 1 {
		interactionError(fmt.Errorf("usage: answer <paneId> [--prompt id <n> [text] | -- <text>]"))
	}
	pane := args[0]
	rest := args[1:]
	interrupt := false
	timeout := 20 * time.Second
	filtered := make([]string, 0, len(rest))
	for i := 0; i < len(rest); i++ {
		if rest[i] == "--" {
			filtered = append(filtered, rest[i:]...)
			break
		}
		if rest[i] == "--interrupt" {
			interrupt = true
			continue
		}
		if rest[i] == "--timeout" {
			if i+1 >= len(rest) {
				interactionError(fmt.Errorf("invalid-arguments"))
			}
			d, e := time.ParseDuration(rest[i+1])
			if e != nil || d <= 0 {
				interactionError(fmt.Errorf("invalid-arguments"))
			}
			timeout = d
			i++
			continue
		}
		filtered = append(filtered, rest[i])
	}
	rest = filtered
	if interrupt && len(rest) > 0 && rest[0] == "--prompt" {
		interactionError(fmt.Errorf("bad-request"))
	}
	if interrupt && len(rest) > 0 && rest[0] == "--question" {
		interactionError(fmt.Errorf("bad-request"))
	}
	promptID := ""
	questionID := ""
	hasQuestion := false
	hasPrompt := false
	number := 0
	hasNumber := false
	text := ""
	if len(rest) > 0 && rest[0] == "--question" {
		if len(rest) < 3 {
			interactionError(fmt.Errorf("question-needs-option"))
		}
		questionID = rest[1]
		hasQuestion = true
		n, e := strconv.Atoi(rest[2])
		if e != nil {
			interactionError(fmt.Errorf("invalid-option"))
		}
		number = n
		hasNumber = true
		if len(rest) > 3 {
			text = strings.Join(rest[3:], " ")
		}
	} else if len(rest) > 0 && rest[0] == "--prompt" {
		if len(rest) < 3 {
			interactionError(fmt.Errorf("prompt-needs-option"))
		}
		promptID = rest[1]
		hasPrompt = true
		n, e := strconv.Atoi(rest[2])
		if e != nil {
			interactionError(fmt.Errorf("invalid-option"))
		}
		number = n
		hasNumber = true
		if len(rest) > 3 {
			text = strings.Join(rest[3:], " ")
		}
	} else {
		if len(rest) == 0 || rest[0] != "--" || len(rest) < 2 {
			interactionError(fmt.Errorf("empty-text"))
		}
		text = strings.Join(rest[1:], " ")
	}
	_, _, wl, socket, cli, err := localCommandContext()
	if err != nil {
		interactionError(err)
	}
	var result hire.AnswerResult
	if interrupt {
		result, err = hire.RunAnswerInterrupt(context.Background(), cli, socket, wl, pane, text, timeout, config.LoadRuntime().HomeDir)
	} else if hasQuestion {
		result, err = hire.RunAnswerQuestion(context.Background(), cli, socket, wl, pane, questionID, number, text, config.LoadRuntime().HomeDir)
	} else {
		result, err = hire.RunAnswer(context.Background(), cli, socket, wl, pane, "", promptID, number, text, hasNumber, hasPrompt, config.LoadRuntime().HomeDir)
	}
	if err != nil {
		interactionError(err)
	}
	writeJSON(result)
}

func runInterruptCLI(args []string) {
	if helpFlagRequested(args) {
		fmt.Print(interruptCLIHelpText)
		return
	}
	if len(args) < 1 {
		interactionError(fmt.Errorf("usage: interrupt <paneId> [--timeout duration]"))
	}
	pane := args[0]
	timeout := 20 * time.Second
	fs := flag.NewFlagSet("interrupt", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.DurationVar(&timeout, "timeout", timeout, "")
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || timeout <= 0 {
		interactionError(fmt.Errorf("invalid-arguments"))
	}
	caller, _, wl, socket, cli, err := localCommandContext()
	if err != nil {
		interactionError(err)
	}
	if pane == caller {
		interactionError(fmt.Errorf("own-pane"))
	}
	result, err := hire.RunInterrupt(context.Background(), cli, socket, wl, pane, timeout, config.LoadRuntime().HomeDir)
	if err != nil {
		interactionError(err)
	}
	writeJSON(result)
}

func runDismissCLI(args []string) {
	if helpFlagRequested(args) {
		fmt.Print(dismissCLIHelpText)
		return
	}
	if len(args) != 1 {
		interactionError(fmt.Errorf("usage: dismiss <paneId>"))
	}
	pane := args[0]
	caller, _, wl, socket, cli, err := localCommandContext()
	if err != nil {
		interactionError(err)
	}
	if pane == caller {
		interactionError(fmt.Errorf("own-pane"))
	}
	if err := hire.RunDismiss(context.Background(), cli, socket, wl, pane, config.LoadRuntime().HomeDir); err != nil {
		interactionError(err)
	}
	writeJSON(map[string]string{"status": "dismissed", "paneId": pane})
}

func runHiredCLI(args []string) {
	if helpFlagRequested(args) {
		fmt.Print(hiredCLIHelpText)
		return
	}
	if len(args) != 0 {
		interactionError(fmt.Errorf("usage: hired"))
	}
	worklaneID := os.Getenv("ZENTTY_WORKLANE_ID")
	if worklaneID == "" {
		interactionError(fmt.Errorf("no-worklane"))
	}
	cli, err := exec.LookPath("zentty")
	if err != nil {
		interactionError(fmt.Errorf("office-unavailable"))
	}
	rt := config.LoadRuntime()
	if err := setClientPaneSource(rt.HomeDir); err != nil {
		interactionError(err)
	}
	agents, err := hire.ListHiredAgents(context.Background(), rt.HomeDir, cli, os.Getenv("ZENTTY_INSTANCE_SOCKET"), worklaneID, os.Getenv("ZENTTY_PANE_ID"))
	if err != nil {
		interactionError(err)
	}
	writeJSON(agents)
}
