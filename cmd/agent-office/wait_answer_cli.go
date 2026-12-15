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

	"github.com/alexpalyan/agent-office/internal/hire"
)

func writeJSON(v any) { _ = json.NewEncoder(os.Stdout).Encode(v) }
func interactionErrorPayload(err error) map[string]any {
	payload := map[string]any{"status": "error", "reason": err.Error()}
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
	pane, token, wl, socket := os.Getenv("ZENTTY_PANE_ID"), os.Getenv("ZENTTY_PANE_TOKEN"), os.Getenv("ZENTTY_WORKLANE_ID"), os.Getenv("ZENTTY_INSTANCE_SOCKET")
	if err := hire.ValidateLocalIdentity(pane, token, wl, socket); err != nil {
		return "", "", "", "", "", err
	}
	cli, err := exec.LookPath("zentty")
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("zentty-unavailable")
	}
	return pane, token, wl, socket, cli, nil
}
func runWaitCLI(args []string) {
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
		if s == "idle" || s == "waiting" || s == "exited" {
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
	err = hire.RunWait(ctx, cli, socket, wl, pane, *tail, *timeout, func(r hire.WaitResult) error {
		if r.Event != "timeout" && !allowed[r.Event] {
			return hire.ErrWaitContinue
		}
		writeJSON(r)
		emitted = true
		return nil
	})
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
	if len(args) < 1 {
		interactionError(fmt.Errorf("usage: answer <paneId> [--prompt id <n> [text] | -- <text>]"))
	}
	pane := args[0]
	rest := args[1:]
	promptID := ""
	hasPrompt := false
	number := 0
	hasNumber := false
	text := ""
	if len(rest) > 0 && rest[0] == "--prompt" {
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
	result, err := hire.RunAnswer(context.Background(), cli, socket, wl, pane, "", promptID, number, text, hasNumber, hasPrompt)
	if err != nil {
		interactionError(err)
	}
	writeJSON(result)
}
