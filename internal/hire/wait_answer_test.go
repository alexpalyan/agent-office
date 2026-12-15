package hire

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFilterPaneEventsDropsOtherPanes(t *testing.T) {
	raw := `{"type":"agent.phase","ts":"a","paneId":"pn_11111111-1111-1111-1111-111111111111","phase":"running"}` + "\n" +
		`{"type":"agent.phase","ts":"b","paneId":"pn_22222222-2222-2222-2222-222222222222","phase":"idle"}`
	got := filterPaneEvents(raw, "pn_11111111-1111-1111-1111-111111111111")
	if len(got) != 1 || got[0].TS != "a" {
		t.Fatalf("filtered events = %#v", got)
	}
}

func TestFilterPaneEventsFindsNestedAndSnakeCasePaneIDs(t *testing.T) {
	raw := `{"type":"agent.phase","context":{"pane_id":"pn_11111111-1111-1111-1111-111111111111"},"phase":"running"}` + "\n" +
		`{"type":"agent.phase","context":{"pane_id":"pn_22222222-2222-2222-2222-222222222222"},"phase":"idle"}`
	got := filterPaneEvents(raw, "pn_11111111-1111-1111-1111-111111111111")
	if len(got) != 1 || got[0].Phase != "running" {
		t.Fatalf("nested filtered events = %#v", got)
	}
}

func TestParseCodexPermissionAndClaudeOther(t *testing.T) {
	codex := `Would you like to run the following command?
Environment: local
Reason: check the shell
$ echo hi
› 1. Yes, proceed (y)
2. Yes, and don't ask again for commands that start with echo (p)
3. No, and tell Codex what to do differently (esc)
Press enter to confirm or esc to cancel`
	p, ok := parseScreen("codex", codex)
	if !ok || len(p.Options) != 3 || !p.Options[2].Text || p.Selected != 0 || !strings.Contains(p.Question, "Reason: check the shell") || !strings.Contains(p.Question, "echo hi") {
		t.Fatalf("Codex prompt = %#v, %v", p, ok)
	}
	claude := "Use AskUserQuestion to ask this\nAsk · Color\n\nWhat color?\n❯ 1. Red\n     Choose red\n  2. Blue\n     Choose blue\n  3. Green\n     Choose green\n  4. Other\n     Type a different color\n  5. Type something else"
	p, ok = parseScreen("claude", claude)
	if !ok || len(p.Options) != 5 || !p.Options[3].Text || !p.Options[4].Text || p.Question != "What color?" || p.Selected != 0 {
		t.Fatalf("Claude prompt = %#v, %v", p, ok)
	}
	if promptID(p) == "" {
		t.Fatal("missing prompt id")
	}
}

func TestScreenTrimOnlyBlankEdges(t *testing.T) {
	got := trimBlankEdges("\n\nalpha\n\n beta \n\n")
	if got != "alpha\n\n beta " || strings.Contains(got, "\r") {
		t.Fatalf("trimmed screen = %q", got)
	}
}

func TestResolvedClaudeMenuIsNotWaiting(t *testing.T) {
	screen := "Ask · Color\n\nWhat color?\n❯ 1. Red\n  2. Other\n\nAnswered Claude's questions:\n  What color? → Red\n\n⏺ received"
	if _, ok := parseScreen("claude", screen); ok {
		t.Fatal("resolved menu parsed as active")
	}
}

func TestWaitAndAnswerRejectPaneWithoutAgentTool(t *testing.T) {
	p := targetPane{ID: "pn_11111111-1111-1111-1111-111111111111", Worklane: "wl_11111111-1111-1111-1111-111111111111", Token: "token", Status: "idle"}
	err := validateTargetPane(p, p.Worklane)
	if err == nil || err.Error() != "no-agent" {
		t.Fatalf("empty agentTool error=%v, want no-agent", err)
	}
}

func TestRunWaitWaitsForEventsWhenIdleIsExcluded(t *testing.T) {
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "list-count")
	cli := fakeWaitCLI(t, logPath, `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2100*time.Millisecond)
	defer cancel()
	var timeoutSeen bool
	err := RunWait(ctx, cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 2100*time.Millisecond, func(r WaitResult) error {
		if r.Event == "timeout" {
			timeoutSeen = true
		}
		return ErrWaitContinue
	})
	if !errors.Is(err, context.DeadlineExceeded) || !timeoutSeen {
		t.Fatalf("RunWait err=%v timeout event=%t", err, timeoutSeen)
	}
	data, e := os.ReadFile(logPath)
	if e != nil {
		t.Fatal(e)
	}
	calls := strings.Count(string(data), "list\n")
	if calls > 4 {
		t.Fatalf("list calls in 2.1s=%d, want at most 4", calls)
	}
}

func TestRunWaitReturnsPaneExitedWhenExitedIsFilteredOut(t *testing.T) {
	cli := fakeWaitCLI(t, filepath.Join(t.TempDir(), "list-count"), `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"exited"}`)
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, time.Second, func(WaitResult) error { return ErrWaitContinue })
	if err == nil || err.Error() != "pane-exited" {
		t.Fatalf("RunWait err=%v, want pane-exited", err)
	}
}

func TestRunWaitWaitsForAgentRegistrationAfterHire(t *testing.T) {
	tmp := t.TempDir()
	count := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token")
    n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q
    if [ "$n" -lt 3 ]; then printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentStatus":"idle"}]\n'
    else printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]\n'; fi ;;
  "pane read") : ;;
  *) exit 0 ;;
esac
`, count, count, count)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var got WaitResult
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 4*time.Second, func(r WaitResult) error { got = r; return nil })
	if err != nil || got.Event != "idle" || got.Agent != "claude" {
		t.Fatalf("RunWait result=%#v err=%v", got, err)
	}
	n, _ := os.ReadFile(count)
	if strings.TrimSpace(string(n)) != "3" {
		t.Fatalf("agent registration polls=%q", n)
	}
}

func TestRunWaitEmitsAlreadyIdleImmediately(t *testing.T) {
	cli := fakeWaitCLI(t, filepath.Join(t.TempDir(), "calls"), `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}`)
	var got WaitResult
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, time.Second, func(r WaitResult) error { got = r; return nil })
	if err != nil || got.Event != "idle" {
		t.Fatalf("RunWait result=%#v err=%v", got, err)
	}
}

func TestWaitForTurnStartRequiresRunningRatherThanScreenChange(t *testing.T) {
	tmp := t.TempDir()
	state := filepath.Join(tmp, "state")
	if err := os.WriteFile(state, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]\n' ;;
  "pane read") cat %q ;;
  *) exit 0 ;;
esac
`, state)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if waitForTurnStart(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "before", false, 200*time.Millisecond) {
		t.Fatal("unchanged screen started a turn")
	}
	if err := os.WriteFile(state, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	if waitForTurnStart(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "before", false, 200*time.Millisecond) {
		t.Fatal("screen change alone was treated as a started turn")
	}
}

func TestSendCodexTextRetriesEnterWithoutInterruptAndReturnsScreen(t *testing.T) {
	cli, log := fakeCodexSubmitCLI(t, false)
	err := sendCodexText(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "token", "long message", "composer", false, 10*time.Millisecond, 50*time.Millisecond)
	var screenErr *ScreenError
	if !errors.As(err, &screenErr) || screenErr.Error() != "agent-not-started" || screenErr.Screen != "composer" {
		t.Fatalf("sendCodexText error=%v, want agent-not-started", err)
	}
	data, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	want := "send\nEnter\nEnter\n"
	if string(data) != want {
		t.Fatalf("Codex send sequence=%q, want %q", data, want)
	}
	if strings.Contains(string(data), "C-c") {
		t.Fatalf("Codex answer sent C-c: %q", data)
	}
}

func TestSendCodexTextReportsOnlyRunningAsSuccess(t *testing.T) {
	cli, log := fakeCodexSubmitCLI(t, true)
	err := sendCodexText(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "token", "long message", "composer", false, 10*time.Millisecond, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("sendCodexText error=%v", err)
	}
	data, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(data) != "send\nEnter\nEnter\n" {
		t.Fatalf("Codex successful send sequence=%q", data)
	}
}

func TestCodexComposerNotEmpty(t *testing.T) {
	empty := "› Reply with exactly BLUE\n• BLUE\n  Worked for <1s\n› Ask Codex to do anything\n  GPT-5.6 model · directory\n  ← for agents"
	if codexComposerNotEmpty(empty) {
		t.Fatal("placeholder composer marked non-empty")
	}
	for _, screen := range []string{
		"› Reply with exactly BLUE\n• BLUE\n  Worked for <1s\n› unfinished text\n  GPT-5.6 model · directory",
		"› Reply with exactly BLUE\n• BLUE\n  Worked for <1s\n› Ask Codex to do anything\n  unfinished continuation\n  GPT-5.6 model · directory",
	} {
		if !codexComposerNotEmpty(screen) {
			t.Fatalf("non-empty composer not detected in %q", screen)
		}
	}
}

func TestRunAnswerRejectsNonEmptyCodexComposerBeforeSending(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	log := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	screen := "› previous question\n• previous answer\n  Worked for 1s\n› unsent draft\n  GPT-5.6 model · directory"
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}]\n' ;;
  "pane read") printf '%%b' %q ;;
  "pane send"|"pane send-key") echo called >> %q ;;
  *) exit 0 ;;
esac
`, screen, log)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", "", 0, "new answer", false, false)
	if err == nil || err.Error() != "composer-not-empty" {
		t.Fatalf("RunAnswer error=%v, want composer-not-empty", err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("CLI sent input despite non-empty composer; log stat error=%v", err)
	}
}

func TestRunAnswerReportsSuccessWhenCodexClosesPanel(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	alive := filepath.Join(tmp, "alive")
	log := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	if err := os.WriteFile(alive, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	screen := "› previous request\n• previous response\n  Worked for 1s\n› Ask Codex to do anything\n  GPT-5.6 · directory"
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token")
    if [ "$(cat %q)" = "1" ]; then printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}]\n'; else printf '[]\n'; fi ;;
  "list --json") printf '[]\n' ;;
  "pane read") printf '%%b' %q ;;
  "pane send") echo send >> %q ;;
  "pane send-key") echo Enter >> %q; printf '0' > %q ;;
  *) exit 0 ;;
esac
`, alive, screen, log, log, alive)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", "", 0, "/quit", false, false)
	if err != nil || got.Status != "answered" || !got.Exited {
		t.Fatalf("RunAnswer=%#v err=%v, want answered with exited=true", got, err)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(calls) != "send\nEnter\n" {
		t.Fatalf("Codex quit calls=%q, want send then Enter", calls)
	}
}

func TestRunAnswerReportsSuccessWhenClaudeExitsAfterMessage(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	alive := filepath.Join(tmp, "alive")
	log := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	if err := os.WriteFile(alive, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token")
    if [ "$(cat %q)" = "1" ]; then printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]\n'; else printf '[]\n'; fi ;;
  "list --json") printf '[]\n' ;;
  "pane read") printf 'Claude composer' ;;
  "pane send") echo send >> %q; printf '0' > %q ;;
  *) exit 0 ;;
esac
`, alive, log, alive)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "claude", "", 0, "/exit", false, false)
	if err != nil || got.Status != "answered" || !got.Exited {
		t.Fatalf("RunAnswer=%#v err=%v, want answered with exited=true", got, err)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil || string(calls) != "send\n" {
		t.Fatalf("Claude exit send log=%q err=%v", calls, readErr)
	}
}

func TestWaitAndAnswerRejectEmptyOrInvalidPaneID(t *testing.T) {
	for _, pane := range []string{"", "bad-id", "pn_"} {
		t.Run(fmt.Sprintf("pane_%q", pane), func(t *testing.T) {
			err := RunWait(context.Background(), "unused", "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", pane, 40, time.Second, func(WaitResult) error { return nil })
			if err == nil || err.Error() != "invalid-pane" {
				t.Fatalf("RunWait error=%v, want invalid-pane", err)
			}
			_, err = RunAnswer(context.Background(), "unused", "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", pane, "claude", "", 0, "bye", false, false)
			if err == nil || err.Error() != "invalid-pane" {
				t.Fatalf("RunAnswer error=%v, want invalid-pane", err)
			}
		})
	}
}

func TestRunAnswerRejectsScreenChangeWithoutRunningOnNonCodex(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	state := filepath.Join(tmp, "state")
	if err := os.WriteFile(state, []byte("idle composer"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]\n' ;;
  "pane read") cat %q ;;
  "pane send") printf 'new message\n' > %q ;;
  *) exit 0 ;;
esac
`, state, state)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "claude", "", 0, "hello", false, false)
	if err == nil || err.Error() != "agent-not-started" || got.Status != "" {
		t.Fatalf("RunAnswer=%#v err=%v, want agent-not-started", got, err)
	}
}

func TestLastCodexReplySkipsComposerAndHints(t *testing.T) {
	screen := "› Reply with exactly the word BLUE and nothing else. Do not run any commands.\n• BLUE\n  Worked for <1s • 20:26\n› Ask Codex to do anything\n  GPT-5.6-Luna low · ~/Development/freedayko/office · Reply READY\n  ← for agents · ? for shortcuts"
	if got := lastCodexReply(screen); got != "BLUE" {
		t.Fatalf("lastCodexReply=%q, want BLUE", got)
	}
}

func TestLastCodexReplyKeepsMultilineBlockAndRequiresWorkedFor(t *testing.T) {
	screen := "› Old request\n• OLD\nWorked for 1s\n› Reply with exactly the word BLUE and nothing else.\n• 1 2 3 4 5 6 7 8 9 10\n  11 12 13 14 15 16 17 18 19 20\n  DONE\n  Worked for <1s • 20:38\n› Ask Codex to do anything\n  GPT-5.6 · ⚠ 3 warnings · f2 to view"
	want := "1 2 3 4 5 6 7 8 9 10\n11 12 13 14 15 16 17 18 19 20\nDONE"
	if got := lastCodexReply(screen); got != want {
		t.Fatalf("multiline lastCodexReply=%q, want %q", got, want)
	}
	withoutCompletion := strings.Replace(screen, "  Worked for <1s • 20:38", "", 1)
	if got := lastCodexReply(withoutCompletion); got != "" {
		t.Fatalf("unterminated lastCodexReply=%q, want empty", got)
	}
}

func TestLastCodexReplyOmitsTipLine(t *testing.T) {
	screen := "› Write the numbers … DONE2. Do not run any commands.\n• 1 2 3 … 40\n  DONE2\n  └ Tip: When goals are enabled, use /goal to set or inspect the objective for a long-running task.\n  Worked for 2s • 20:47"
	if got := lastCodexReply(screen); got != "1 2 3 … 40\nDONE2" {
		t.Fatalf("lastCodexReply=%q, want answer without tip", got)
	}
}

func TestEmitWaitReadsExpandedCodexTail(t *testing.T) {
	tmp := t.TempDir()
	fixture := filepath.Join(tmp, "screen")
	log := filepath.Join(tmp, "tails")
	screen := "› Reply with exactly the word BLUE and nothing else. Do not run any commands.\n• BLUE\n  Worked for <1s • 20:26\n› Ask Codex to do anything\n  GPT-5.6-Luna low · ~/Development/freedayko/office · Reply READY\n  ← for agents · ? for shortcuts"
	if err := os.WriteFile(fixture, []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pane read") case "$*" in *"--lines 80"*) echo 80 >> %q ;; *) echo 10 >> %q ;; esac; cat %q ;;
  *) exit 0 ;;
esac
`, log, log, fixture)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var got WaitResult
	err := emitWait(func(r WaitResult) error { got = r; return nil }, context.Background(), "pn_11111111-1111-1111-1111-111111111111", targetPane{Agent: "Codex", Token: "token"}, "idle", 10, cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastReply != "BLUE" || got.Screen != screen {
		t.Fatalf("emitWait reply=%q screen=%q", got.LastReply, got.Screen)
	}
	tails, _ := os.ReadFile(log)
	if !strings.Contains(string(tails), "80") || !strings.Contains(string(tails), "10") {
		t.Fatalf("read tails = %q", tails)
	}
}

func fakeWaitCLI(t *testing.T, logPath, row string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf 'list\n' >> %q; printf '[%s]\n' %q ;;
  "list --json") printf '[]\n' ;;
  "pane read") : ;;
  "events --json") exec sleep 10 ;;
  *) exit 0 ;;
esac
`, logPath, row, row)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeCodexSubmitCLI(t *testing.T, startsOnEnter bool) (string, string) {
	t.Helper()
	tmp := t.TempDir()
	cli := filepath.Join(tmp, "zentty")
	log := filepath.Join(tmp, "calls")
	status := filepath.Join(tmp, "status")
	enterCount := filepath.Join(tmp, "enters")
	if err := os.WriteFile(status, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := ""
	if startsOnEnter {
		start = fmt.Sprintf(`n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q; [ "$n" -ge 2 ] && printf 'running' > %q || :`, enterCount, enterCount, enterCount, status)
	} else {
		start = fmt.Sprintf(`n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q`, enterCount, enterCount, enterCount)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pane send-key")
    case "$*" in *" C-c") echo C-c >> %q ;; *" Enter") echo Enter >> %q; %s ;; esac ;;
  "pane send") echo send >> %q ;;
  "list --include-control-token") state=$(cat %q); printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"%%s"}]\n' "$state" ;;
  "pane read") printf 'composer' ;;
  *) exit 0 ;;
esac
`, log, log, start, log, status)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return cli, log
}
