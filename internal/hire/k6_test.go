package hire

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/transcript"
)

const k6Pane = "pn_11111111-1111-1111-1111-111111111111"
const k6Worklane = "wl_11111111-1111-1111-1111-111111111111"
const k6Token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestGeminiCancelledIdleAnswerResetsNeedsInputOrUsesForceFallback(t *testing.T) {
	for _, tc := range []struct {
		name           string
		helperSucceeds bool
		wantForce      bool
	}{
		{name: "synthetic hook clears status", helperSucceeds: true},
		{name: "force fallback", helperSucceeds: false, wantForce: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ZENTTY_PANE_ID", "")
			t.Setenv("AGENT_OFFICE_HIRED", "")
			cli, calls := k6GeminiAnswerCLI(t, "> Type your message or @file\nworkspace /work branch main sandbox default /model", tc.helperSucceeds)
			_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "", 0, "continue", false, false, t.TempDir())
			if err != nil {
				t.Fatalf("RunAnswer: %v", err)
			}
			data, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			if !strings.Contains(got, "gemini-hook") || !strings.Contains(got, `"hook_event_name":"AfterAgent"`) {
				t.Fatalf("synthetic hook call missing: %q", got)
			}
			if !strings.Contains(got, "pane send") {
				t.Fatalf("message was not sent: %q", got)
			}
			if !strings.Contains(got, "pane send --paste") {
				t.Fatalf("Gemini text was not pasted: %q", got)
			}
			hasForce := strings.Contains(got, "pane send --paste --no-enter --force") || strings.Contains(got, "pane send --force")
			if hasForce != tc.wantForce {
				t.Fatalf("force send mismatch, wantForce=%t calls=%q", tc.wantForce, got)
			}
			if !strings.Contains(got, "ZENTTY_WORKLANE_ID="+k6Worklane) || !strings.Contains(got, "ZENTTY_PANE_ID="+k6Pane) || !strings.Contains(got, "ZENTTY_PANE_TOKEN="+k6Token) {
				t.Fatalf("hook helper missing target identity: %q", got)
			}
		})
	}
}

func TestGeminiAnswerPastesQuestionMarks(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	cli, calls := k6GeminiAnswerCLI(t, "> Type your message or @file\nworkspace /work branch main sandbox default /model", true)
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "", 0, "Which animal?", false, false, t.TempDir()); err != nil {
		t.Fatalf("RunAnswer: %v", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "pane send --paste") || !strings.Contains(string(data), "Which animal?") {
		t.Fatalf("Gemini question was not pasted intact: %q", data)
	}
	if !strings.Contains(string(data), "pane send --paste --no-enter") || !strings.Contains(string(data), "pane send-key ") || !strings.HasSuffix(strings.TrimSpace(string(data)), " Enter") {
		t.Fatalf("paste did not use a delayed separate Enter: %q", data)
	}
}

func TestGeminiEnterFailureRestoresLastAnswerAt(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	turnAt := time.Now().UTC().Add(-5 * time.Second)
	path := writeGeminiHireTranscript(t, home, `{"id":"g1","type":"gemini","timestamp":"`+turnAt.Format(time.RFC3339Nano)+`","content":"finished"}`+"\n")
	previous := turnAt.Add(-time.Second)
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{Agent: "gemini", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC(), TranscriptPath: path, LastAnswerAt: previous}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli, status, calls := filepath.Join(dir, "zentty"), filepath.Join(dir, "status"), filepath.Join(dir, "calls")
	screen := filepath.Join(dir, "screen")
	if err := os.WriteFile(status, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(screen, []byte("> Type your message\nworkspace /work branch main sandbox default /model"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Gemini","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  "pane send") echo "$*" >> %q; printf running > %q ;;
  "pane send-key") echo "$*" >> %q; echo 'synthetic Enter failure' >&2; exit 2 ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, status, k6Pane, k6Worklane, screen, calls, status, calls)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "", 0, "Question?", false, false, home); err == nil {
		t.Fatal("RunAnswer succeeded despite the Enter failure")
	}
	data, err := os.ReadFile(filepath.Join(hiredRecordsDir(home), k6Pane+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record hiredPaneRecord
	if json.Unmarshal(data, &record) != nil || !record.LastAnswerAt.Equal(previous) {
		t.Fatalf("LastAnswerAt after Enter failure=%s, want restored %s", record.LastAnswerAt, previous)
	}
}

func TestGeminiTrustMenuWaitAnswerPromptChangeAndDisappearance(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	t.Run("wait exposes trust menu over ask user", func(t *testing.T) {
		cli, _ := k6GeminiAnswerCLI(t, geminiTrustFolderMenu, true)
		var got WaitResult
		err := RunWait(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, 40, time.Second, func(result WaitResult) error {
			got = result
			return nil
		}, t.TempDir())
		if err != nil || got.Event != "waiting" || got.Question != "Do you trust the files in this folder?" || len(got.Options) != 3 {
			t.Fatalf("wait result=%#v err=%v", got, err)
		}
	})
	t.Run("old ask user prompt is rejected without key presses", func(t *testing.T) {
		cli, calls := k6GeminiAnswerCLI(t, geminiTrustFolderMenu, true)
		if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "old-question-id", 1, "", true, true, t.TempDir()); err == nil || err.Error() != "prompt-changed" {
			t.Fatalf("RunAnswer error=%v, want prompt-changed", err)
		}
		data, _ := os.ReadFile(calls)
		if strings.Contains(string(data), "pane send-key") || strings.Contains(string(data), "pane send ") {
			t.Fatalf("stale prompt generated input: %q", data)
		}
	})
	t.Run("answer returns when trust menu disappears", func(t *testing.T) {
		dir := t.TempDir()
		cli, screenPath, calls := filepath.Join(dir, "zentty"), filepath.Join(dir, "screen"), filepath.Join(dir, "calls")
		status := filepath.Join(dir, "status")
		if err := os.WriteFile(status, []byte("needs-input"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(screenPath, []byte(geminiTrustFolderMenu), 0o600); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Gemini","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  "pane send-key") echo "$*" >> %q; printf 'Gemini restarted after trust\n' > %q ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, status, k6Pane, k6Worklane, screenPath, calls, screenPath)
		if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		prompt, ok := parseGeminiTrustMenu(geminiTrustFolderMenu)
		if !ok {
			t.Fatal("trust fixture did not parse")
		}
		if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", promptID(prompt), 1, "", true, true, dir); err != nil {
			t.Fatalf("RunAnswer after trust menu disappeared: %v", err)
		}
		data, err := os.ReadFile(calls)
		if err != nil || !strings.Contains(string(data), "pane send-key --force") || !strings.HasSuffix(strings.TrimSpace(string(data)), " Enter") {
			t.Fatalf("trust selection calls=%q err=%v", data, err)
		}
	})
}

func TestGeminiAskUserAdvancesThroughReviewAndSubmits(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	rows := `{"id":"g1","type":"gemini","toolCalls":[{"id":"ask_user__flow","name":"ask_user","status":"scheduled","args":{"questions":[{"question":"Size?","options":[{"label":"Large"},{"label":"Small"}]},{"question":"Shape?","options":[{"label":"Circle"},{"label":"Square"}]}]}}]}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{Agent: "gemini", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC(), TranscriptPath: path}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli, screenPath, stepPath, calls := filepath.Join(dir, "zentty"), filepath.Join(dir, "screen"), filepath.Join(dir, "step"), filepath.Join(dir, "calls")
	status := filepath.Join(dir, "status")
	if err := os.WriteFile(status, []byte("needs-input"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stepPath, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := geminiAskWindow("Size?", "● 1. Large\n  2. Small")
	second := geminiAskWindow("Shape?", "● 1. Circle\n  2. Square")
	if err := os.WriteFile(screenPath, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Gemini","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  "pane send-key")
    echo "$*" >> %q
    n=$(cat %q); n=$((n+1)); printf %%s "$n" > %q
    case "$n" in 1) cat %q > %q ;; 2) cat %q > %q ;; 3) printf 'Gemini submitted\n' > %q ;; esac ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, status, k6Pane, k6Worklane, screenPath, calls, stepPath, stepPath, filepath.Join(dir, "q2"), screenPath, filepath.Join(dir, "review"), screenPath, screenPath)
	if err := os.WriteFile(filepath.Join(dir, "q2"), []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "review"), []byte(geminiAskReviewWindow), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	firstPrompt, ok := resolveGeminiAskUserPrompt(path, first)
	if !ok {
		t.Fatal("first question not recognized")
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", promptID(firstPrompt), 1, "", true, true, home); err != nil {
		t.Fatalf("submit first question: %v", err)
	}
	secondPrompt, ok := resolveGeminiAskUserPrompt(path, second)
	if !ok {
		t.Fatal("second question not recognized")
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", promptID(secondPrompt), 1, "", true, true, home); err != nil {
		t.Fatalf("submit second question: %v", err)
	}
	review, ok := resolveGeminiAskUserPrompt(path, geminiAskReviewWindow)
	if !ok {
		t.Fatal("Review prompt not recognized")
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", promptID(review), 2, "", true, true, home); err == nil || err.Error() != "bad-option" {
		t.Fatalf("Review option 2 error=%v, want bad-option", err)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", promptID(review), 1, "", true, true, home); err != nil {
		t.Fatalf("submit Review: %v", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected one Enter per question and Review, calls=%q", data)
	}
	for _, line := range lines {
		if !strings.HasSuffix(line, " Enter") {
			t.Errorf("non-Enter key sent: %q", line)
		}
	}
}

func TestRunAnswerUsesRawNeedsInputAfterTranscriptResolvesGeminiIdle(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := writeGeminiHireTranscript(t, home, `{"id":"g1","type":"gemini","toolCalls":[{"status":"cancelled"}]}`+"\n")
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{
		Agent: "gemini", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: os.Getpid(),
		BootTime: boot, CreatedAt: time.Now().UTC(), TranscriptPath: path,
	}); err != nil {
		t.Fatal(err)
	}
	cli, calls := k6GeminiAnswerCLI(t, "> Type your message\nworkspace /work branch main sandbox default /model", true)
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "", 0, "continue", false, false, home); err != nil {
		t.Fatalf("RunAnswer: %v", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "gemini-hook") || !strings.Contains(string(data), "pane send") {
		t.Fatalf("stale needs-input was not cleared before sending: %q", data)
	}
}

func TestRunAnswerForcesTranscriptIdleAfterAgyCancelOnlyWithoutMenu(t *testing.T) {
	const trustMenu = `Do you trust the contents of this project?

Antigravity CLI requires permission to read, edit, and execute files here.

> Yes, I trust this folder
  No, exit

  ↑/↓ Navigate · enter Confirm`
	for _, tc := range []struct {
		name, rows, screen, wantErr string
		wantForce                   bool
	}{
		{name: "cancelled transcript overrides stale running", rows: `{"type":"PLANNER_RESPONSE","status":"CANCELED","content":""}` + "\n", screen: "Antigravity ready", wantForce: true},
		{name: "running transcript remains busy", rows: `{"type":"USER_INPUT","content":"still working"}` + "\n", screen: "Antigravity working", wantErr: "agent-busy"},
		{name: "visible menu blocks plain text", rows: `{"type":"PLANNER_RESPONSE","status":"CANCELED","content":""}` + "\n", screen: trustMenu, wantErr: "prompt-needs-option"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ZENTTY_PANE_ID", "")
			t.Setenv("AGENT_OFFICE_HIRED", "")
			home := t.TempDir()
			t.Setenv("HOME", home)
			sessionID := "antigravity:synthetic-conversation"
			path := agyTranscriptPath(sessionID, home)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.rows), 0o600); err != nil {
				t.Fatal(err)
			}
			boot, err := systemBootTime()
			if err != nil {
				t.Fatal(err)
			}
			if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{
				Agent: "agy", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: os.Getpid(),
				BootTime: boot, CreatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			statePath, sentPath := filepath.Join(home, "zentty-state"), filepath.Join(home, "sent")
			if err := os.WriteFile(statePath, []byte("running"), 0o600); err != nil {
				t.Fatal(err)
			}
			cli := filepath.Join(home, "zentty")
			script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Antigravity","agentStatus":"%%s","sessionId":"%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  "pane send") echo "$*" >> %q ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, sessionID, statePath, k6Pane, k6Worklane, filepath.Join(home, "screen"), sentPath)
			if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "screen"), []byte(tc.screen), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "agy", "", 0, "continue", false, false, home)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("RunAnswer err=%v, want %s", err, tc.wantErr)
				}
				if _, statErr := os.Stat(sentPath); !os.IsNotExist(statErr) {
					t.Fatalf("unexpected pane send: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("RunAnswer: %v", err)
			}
			sent, readErr := os.ReadFile(sentPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if strings.Contains(string(sent), "pane send --force") != tc.wantForce {
				t.Fatalf("send=%q, wantForce=%t", sent, tc.wantForce)
			}
		})
	}
}

func TestRunAnswerRefusalRestoresLastAnswerAt(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := writeGeminiHireTranscript(t, home, `{"id":"g1","type":"gemini","content":"finished"}`+"\n")
	old := time.Now().Add(-10 * time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{
		Agent: "gemini", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: os.Getpid(),
		BootTime: boot, CreatedAt: time.Now().UTC(), TranscriptPath: path,
	}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	status := filepath.Join(dir, "status")
	marker := filepath.Join(dir, "refuse-once")
	screen := filepath.Join(dir, "screen")
	if err := os.WriteFile(status, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(screen, []byte("> Type your message\nworkspace /work branch main sandbox default /model"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Gemini","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  "pane send") if [ -f %q ]; then rm %q; echo mid-turn >&2; exit 2; fi; printf running > %q ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, status, k6Pane, k6Worklane, screen, marker, marker, status)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "", 0, "first try", false, false, home); err == nil || err.Error() != "agent-busy" {
		t.Fatalf("first RunAnswer error=%v, want agent-busy", err)
	}
	recordData, err := os.ReadFile(filepath.Join(hiredRecordsDir(home), k6Pane+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record hiredPaneRecord
	if json.Unmarshal(recordData, &record) != nil || !record.LastAnswerAt.IsZero() {
		t.Fatalf("refused send retained LastAnswerAt: %+v", record)
	}
	if got := resolveHiredAgentState(&targetPane{ID: k6Pane, Agent: "gemini", AgentPID: os.Getpid(), HiredRecord: true, TranscriptPath: path}, ""); got != "idle" {
		t.Fatalf("state after refusal=%q, want idle", got)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "", 0, "second try", false, false, home); err != nil {
		t.Fatalf("second RunAnswer after refusal: %v", err)
	}
}

func TestRunAnswerZenttyFailureRestoresLastAnswerAtForNonCodex(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{
		Agent: "gemini", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	status := filepath.Join(dir, "status")
	if err := os.WriteFile(status, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Gemini","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") printf '> Type your message\nworkspace /work branch main sandbox default /model\n' ;;
  "pane send") echo transport-failed >&2; exit 2 ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, status, k6Pane, k6Worklane)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "", 0, "message", false, false, home); err == nil || err.Error() != "zentty-failed" {
		t.Fatalf("RunAnswer error=%v, want zentty-failed", err)
	}
	data, err := os.ReadFile(filepath.Join(hiredRecordsDir(home), k6Pane+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record hiredPaneRecord
	if json.Unmarshal(data, &record) != nil || !record.LastAnswerAt.IsZero() {
		t.Fatalf("failed non-Codex send retained LastAnswerAt: %+v", record)
	}
}

func TestRunAnswerCodexZenttyFailureKeepsLastAnswerAt(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{
		Agent: "codex", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	status := filepath.Join(dir, "status")
	if err := os.WriteFile(status, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Codex","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") printf '› Reply with exactly BLUE\n• BLUE\n  Worked for <1s\n› Ask Codex to do anything\n  GPT-6.2-Sol default · temporary-test-project\n' ;;
  "pane send") echo transport-failed >&2; exit 2 ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, status, k6Pane, k6Worklane)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "codex", "", 0, "message", false, false, home); err == nil || err.Error() != "zentty-failed" {
		t.Fatalf("RunAnswer error=%v, want zentty-failed", err)
	}
	data, err := os.ReadFile(filepath.Join(hiredRecordsDir(home), k6Pane+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record hiredPaneRecord
	if json.Unmarshal(data, &record) != nil || record.LastAnswerAt.IsZero() {
		t.Fatalf("Codex send failure restored LastAnswerAt: %+v", record)
	}
}

func TestRunAnswerSelectsScrolledGeminiCustomOption(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	rows := `{"id":"g1","type":"gemini","toolCalls":[{"id":"ask_user__scroll","name":"ask_user","status":"scheduled","args":{"questions":[{"question":"Which animal?","options":[{"label":"Cat","description":"A domestic feline"},{"label":"Dog","description":"A domestic canine"},{"label":"Bird","description":"A feathered creature"},{"label":"Otter","description":"A semiaquatic mammal"}]}]}}]}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{
		Agent: "gemini", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: os.Getpid(),
		BootTime: boot, CreatedAt: time.Now().UTC(), TranscriptPath: path,
	}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	status := filepath.Join(dir, "status")
	step := filepath.Join(dir, "step")
	calls := filepath.Join(dir, "calls")
	if err := os.WriteFile(status, []byte("needs-input"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(step, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	screens := []string{
		"╭\n│ Answer Questions\n│ Which animal?\n│ ▲\n│ ● 1. Cat\n│     A domestic feline\n│   2. Dog\n│     A domestic canine\n│   3. Bird\n│     A feathered creature\n│ ▼\n│ Enter to select · ↑/↓ to navigate · Esc to cancel\n╰",
		"╭\n│ Answer Questions\n│ Which animal?\n│ ▲\n│   1. Cat\n│     A domestic feline\n│ ● 2. Dog\n│     A domestic canine\n│   3. Bird\n│     A feathered creature\n│ ▼\n│ Enter to select · ↑/↓ to navigate · Esc to cancel\n╰",
		"╭\n│ Answer Questions\n│ Which animal?\n│ ▲\n│   1. Cat\n│     A domestic feline\n│   2. Dog\n│     A domestic canine\n│ ● 3. Bird\n│     A feathered creature\n│ ▼\n│ Enter to select · ↑/↓ to navigate · Esc to cancel\n╰",
		"╭\n│ Answer Questions\n│ Which animal?\n│ ▲\n│   2. Dog\n│     A domestic canine\n│   3. Bird\n│     A feathered creature\n│ ● 4. Otter\n│     A semiaquatic mammal\n│ ▼\n│ Enter to select · ↑/↓ to navigate · Esc to cancel\n╰",
		"╭\n│ Answer Questions\n│ Which animal?\n│ ▲\n│   3. Bird\n│     A feathered creature\n│   4. Otter\n│     A semiaquatic mammal\n│ ● 5. Enter a custom value\n│ Enter to select · ↑/↓ to navigate · Esc to cancel\n╰",
	}
	for i, screen := range screens {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("screen.%d", i)), []byte(screen), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cli := filepath.Join(dir, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Gemini","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q/screen.$(cat %q) ;;
  "pane send-key") echo "$*" >> %q; case "$*" in *" Down") n=$(cat %q); n=$((n+1)); printf %%s "$n" > %q ;; esac ;;
  "pane send") echo "$*" >> %q ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, status, k6Pane, k6Worklane, dir, step, calls, step, step, calls)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	initial, ok := resolveGeminiAskUserPrompt(path, screens[0])
	if !ok || len(initial.Options) != 5 {
		t.Fatalf("initial prompt=%+v ok=%t", initial, ok)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", promptID(initial), 5, "Otter42", true, true, home); err != nil {
		t.Fatalf("RunAnswer option 5: %v", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var downs, enters, textSent int
	for _, line := range lines {
		if strings.HasSuffix(line, " Down") {
			downs++
		}
		if strings.HasSuffix(line, " Enter") {
			enters++
		}
		if strings.Contains(line, " Otter42") && strings.Contains(line, "pane send") {
			textSent++
		}
	}
	if downs != 4 || enters != 2 || textSent != 1 {
		t.Fatalf("navigation to custom option: downs=%d enters=%d textSent=%d calls=%q", downs, enters, textSent, data)
	}
	for _, line := range lines {
		if strings.Contains(line, "pane send ") && strings.Contains(line, "Otter42") && strings.Contains(line, "--paste") {
			t.Fatalf("ask_user custom value unexpectedly used paste: %q", line)
		}
	}
}

func TestGeminiPermissionMenuDoesNotResetOrForceIdleAnswer(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	cli, calls := k6GeminiAnswerCLI(t, geminiPermissionThreeOptions, true)
	_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, "gemini", "", 0, "text", false, false, t.TempDir())
	if err == nil || err.Error() != "prompt-needs-option" {
		t.Fatalf("RunAnswer error=%v, want prompt-needs-option", err)
	}
	data, _ := os.ReadFile(calls)
	if strings.Contains(string(data), "gemini-hook") || strings.Contains(string(data), "pane send --force") {
		t.Fatalf("permission menu was bypassed: %q", data)
	}
}

func TestGeminiWaitIdleResetsStaleNeedsInput(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	cli, calls := k6GeminiAnswerCLI(t, "> Type your message\nworkspace /work branch main sandbox default /model", true)
	var result WaitResult
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, 40, time.Second, func(got WaitResult) error {
		result = got
		return nil
	}, t.TempDir())
	if err != nil || result.Event != "idle" {
		t.Fatalf("RunWait result=%#v err=%v", result, err)
	}
	data, _ := os.ReadFile(calls)
	if !strings.Contains(string(data), "gemini-hook") || !strings.Contains(string(data), `"hook_event_name":"AfterAgent"`) {
		t.Fatalf("wait did not submit synthetic AfterAgent: %q", data)
	}
}

func k6GeminiAnswerCLI(t *testing.T, screen string, hookSucceeds bool) (string, string) {
	t.Helper()
	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	calls := filepath.Join(dir, "calls")
	status := filepath.Join(dir, "status")
	screenPath := filepath.Join(dir, "screen")
	if err := os.WriteFile(status, []byte("needs-input"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(screenPath, []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	hookAction := "exit 1"
	if hookSucceeds {
		hookAction = fmt.Sprintf("printf idle > %q", status)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
  gemini-hook) printf 'gemini-hook %%s ZENTTY_WORKLANE_ID=%%s ZENTTY_PANE_ID=%%s ZENTTY_PANE_TOKEN=%%s ZENTTY_INSTANCE_SOCKET=%%s\n' "$2" "$ZENTTY_WORKLANE_ID" "$ZENTTY_PANE_ID" "$ZENTTY_PANE_TOKEN" "$ZENTTY_INSTANCE_SOCKET" >> %q; %s ;;
  list) printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Gemini","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  pane)
    case "$2" in
      read) cat %q ;;
      send) printf '%%s\n' "$*" >> %q; printf running > %q ;;
      send-key) printf '%%s\n' "$*" >> %q; printf running > %q ;;
      *) exit 0 ;;
    esac ;;
  *) exit 0 ;;
esac
`, calls, hookAction, k6Pane, k6Worklane, k6Token, status, screenPath, calls, status, calls, status)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZENTTY_PANE_TOKEN", "ambient-secret-must-not-be-used")
	t.Setenv("ZENTTY_PANE_ID", "ambient-pane-must-not-be-used")
	return cli, calls
}

func TestDismissHelpersAndOptionsAreScoped(t *testing.T) {
	for _, label := range []string{"node", "notes", "don't", "Yes, and don't ask again for commands that start with no", "annotate", "unknown"} {
		if got := dismissalOption([]WaitOption{{N: 2, Label: label}}); got != 0 {
			t.Errorf("unsafe label %q selected option %d", label, got)
		}
	}
	for _, tc := range []struct {
		name   string
		agent  string
		screen string
		want   int
	}{
		{name: "Gemini permission menu", agent: "gemini", screen: geminiPermissionThreeOptions, want: 3},
		{name: "Codex command permission", agent: "codex", screen: k6CodexPermission, want: 3},
		{name: "Claude command permission", agent: "claude", screen: k6ClaudePermission, want: 3},
	} {
		prompt, ok := parseScreen(tc.agent, tc.screen)
		if !ok || dismissalOption(prompt.Options) != tc.want {
			t.Errorf("%s parsed=%#v ok=%t dismissal option=%d", tc.name, prompt.Options, ok, dismissalOption(prompt.Options))
		}
	}
	if got := dismissalOption([]WaitOption{{N: 2, Label: "No, cancel it"}, {N: 3, Label: "Reject"}}); got != 0 {
		t.Fatalf("multiple refusal options must be ambiguous, got %d", got)
	}
	var calls int
	service := NewService(t.TempDir(), "/bin/agent-office", 3434, Dependencies{
		LookPath:    func(name string) (string, error) { return "/bin/" + name, nil },
		CodexModels: func() ([]Model, error) { calls++; return nil, os.ErrInvalid },
		AgyModels:   func(context.Context) ([]Model, error) { return fallbackModels("agy"), nil },
	})
	_ = service.ListOptionsForAgent(context.Background(), "gemini")
	_ = service.ListOptionsForAgent(context.Background(), "claude")
	if calls != 0 {
		t.Fatalf("Codex model cache read for non-Codex hires: %d calls", calls)
	}
}

const k6CodexPermission = `Would you like to run the following command?
Environment: local
Reason: synthetic fixture
$ echo fixture
› 1. Yes, proceed (y)
2. Yes, and don't ask again for commands that start with node (p)
3. No, and tell Codex what to do differently (esc)
Press enter to confirm or esc to cancel`

const k6ClaudePermission = `Would you like to run the following command?
Environment: local
Reason: synthetic fixture
$ echo fixture
› 1. Yes, proceed
2. Yes, and don't ask again for commands that start with notes
3. No, and tell Claude what to do differently
Press enter to confirm or esc to cancel`

func TestGeminiSessionMetadataUsesOnlyHeaderFields(t *testing.T) {
	home := t.TempDir()
	path := writeGeminiHireTranscript(t, home, `{"sessionId":"fixture-session","kind":"main","cwd":"/tmp/synthetic"}`+"\n")
	id, cwd := transcript.GeminiSessionMetadata(path, home)
	if id != "fixture-session" || cwd != "/tmp/synthetic" {
		t.Fatalf("header metadata=(%q,%q)", id, cwd)
	}
}

func TestGeminiSessionMetadataCanUseSessionFilename(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".gemini", "tmp", "synthetic-project", "chats")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session-20261216-fixtureid.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, cwd := transcript.GeminiSessionMetadata(path, home)
	if id != "fixtureid" || cwd != "" {
		t.Fatalf("filename metadata=(%q,%q)", id, cwd)
	}
}

func TestDismissRejectsOwnHiredPaneAndNonHiredPane(t *testing.T) {
	t.Setenv("AGENT_OFFICE_HIRED", "")
	t.Setenv("ZENTTY_PANE_ID", k6Pane)
	if err := RunDismiss(context.Background(), "unused", "/tmp/zentty.sock", k6Worklane, k6Pane, t.TempDir()); err == nil || err.Error() != "own-pane" {
		t.Fatalf("own pane dismiss error=%v", err)
	}
	t.Setenv("ZENTTY_PANE_ID", "")
	if err := RunDismiss(context.Background(), "unused", "/tmp/zentty.sock", k6Worklane, k6Pane, t.TempDir()); err == nil || err.Error() != "not-hired" {
		t.Fatalf("non-hired dismiss error=%v", err)
	}
	t.Setenv("AGENT_OFFICE_HIRED", "1")
	if err := RunDismiss(context.Background(), "unused", "/tmp/zentty.sock", k6Worklane, "pn_22222222-2222-2222-2222-222222222222", t.TempDir()); err == nil || err.Error() != "hired-cannot-dismiss" {
		t.Fatalf("hired agent dismiss error=%v", err)
	}
}

func TestRunDismissExitsAgentAndRunnerClosesPane(t *testing.T) {
	runDismissRunnerScenario(t, false)
}

func TestRunDismissEscalatesToSIGTERMAndRunnerClosesPane(t *testing.T) {
	oldAgentGrace, oldTermGrace := dismissAgentGracePeriod, dismissTermGracePeriod
	dismissAgentGracePeriod, dismissTermGracePeriod = 100*time.Millisecond, 2*time.Second
	t.Cleanup(func() { dismissAgentGracePeriod, dismissTermGracePeriod = oldAgentGrace, oldTermGrace })
	runDismissRunnerScenario(t, true)
}

func TestRunDismissUsesSIGTERMWhenClaudeStatusIsUnknown(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	boot := time.Unix(1_700_000_000, 0).UTC()
	oldBoot := systemBootTime
	systemBootTime = func() (time.Time, error) { return boot, nil }
	t.Cleanup(func() { systemBootTime = oldBoot })
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	childDone := make(chan error, 1)
	go func() { childDone <- child.Wait() }()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		select {
		case <-childDone:
		case <-time.After(time.Second):
		}
	})
	home := t.TempDir()
	if err := writeHiredPaneRecord(home, k6Pane, hiredPaneRecord{Agent: "claude", WorklaneID: k6Worklane, PID: os.Getpid(), AgentPID: child.Process.Pid, BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"","agentStatus":""}]\n' ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") printf 'Claude ready\n' ;;
  "pane send") echo 'cannot send while agent state is unknown' >&2; exit 2 ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, k6Pane, k6Worklane)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RunDismiss(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, home); err != nil {
		t.Fatalf("RunDismiss err=%v", err)
	}
	select {
	case <-childDone:
	case <-time.After(2 * time.Second):
		t.Fatal("agent child survived the SIGTERM fallback")
	}
}

func TestDismissRunnerChildHelper(t *testing.T) {
	if os.Getenv("AGENT_OFFICE_DISMISS_HELPER") != "1" {
		return
	}
	boot := time.Unix(1_700_000_000, 0).UTC()
	mode := os.Getenv("AGENT_OFFICE_DISMISS_CHILD_MODE")
	program, args := "/bin/sh", []string{"-c", `while [ ! -f "$DISMISS_MARKER" ]; do sleep 0.02; done; exit 7`}
	if mode == "ignore" {
		program, args = "/bin/sleep", []string{"30"}
	}
	if err := runTrackedAgentWithBootTime(os.Getenv("AGENT_OFFICE_TEST_HOME"), "gemini", k6Worklane, k6Pane, program, args, os.Environ(), func() (time.Time, error) {
		return boot, nil
	}); err != nil {
		t.Fatalf("tracked child: %v", err)
	}
}

func runDismissRunnerScenario(t *testing.T, ignoreExit bool) {
	t.Helper()
	boot := time.Unix(1_700_000_000, 0).UTC()
	oldBoot := systemBootTime
	systemBootTime = func() (time.Time, error) { return boot, nil }
	t.Cleanup(func() { systemBootTime = oldBoot })
	t.Setenv("AGENT_OFFICE_HIRED", "")
	t.Setenv("ZENTTY_PANE_ID", "")
	home := t.TempDir()
	if err := os.MkdirAll(hiredRecordsDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "exit-requested")
	status := filepath.Join(dir, "status")
	logPath := filepath.Join(dir, "calls")
	cli := filepath.Join(dir, "zentty")
	if err := os.WriteFile(status, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	mode := "exit"
	if ignoreExit {
		mode = "ignore"
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Gemini","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") printf '> Type your message\nworkspace /work branch main sandbox default /model\n' ;;
  "pane send") echo "$*" >> %q; printf running > %q; %s ;;
  "pane close") echo "$*" >> %q ;;
  *) exit 0 ;;
esac
`, k6Pane, k6Worklane, k6Token, status, k6Pane, k6Worklane, logPath, status, func() string {
		if mode == "exit" {
			return fmt.Sprintf("/usr/bin/touch %q", marker)
		}
		return ":"
	}(), logPath)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZENTTY_CLI_BIN", cli)
	t.Setenv("ZENTTY_PANE_ID", "pn_22222222-2222-2222-2222-222222222222")
	t.Setenv("ZENTTY_PANE_TOKEN", strings.Repeat("a", 64))
	t.Setenv("ZENTTY_WORKLANE_ID", k6Worklane)
	t.Setenv("ZENTTY_INSTANCE_SOCKET", "/tmp/zentty.sock")
	t.Setenv("DISMISS_MARKER", marker)
	if ignoreExit {
		t.Setenv("AGENT_OFFICE_DISMISS_CHILD_MODE", "ignore")
	} else {
		t.Setenv("AGENT_OFFICE_DISMISS_CHILD_MODE", "exit")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDismissRunnerChildHelper$")
	cmd.Env = append(os.Environ(), "AGENT_OFFICE_DISMISS_HELPER=1", "AGENT_OFFICE_TEST_HOME="+home)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	recordPath := filepath.Join(hiredRecordsDir(home), k6Pane+".json")
	var record hiredPaneRecord
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(recordPath)
		if err == nil && jsonUnmarshalRecord(data, &record) == nil && record.AgentPID > 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if record.AgentPID <= 1 {
		t.Fatal("runner did not publish hired-pane record")
	}
	if err := RunDismiss(context.Background(), cli, "/tmp/zentty.sock", k6Worklane, k6Pane, home); err != nil {
		t.Fatalf("RunDismiss: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("dismiss runner exit: %v", err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(data), "pane close") || !strings.Contains(string(data), "pane send") {
		t.Fatalf("dismiss calls=%q err=%v", data, err)
	}
	if _, err := os.Lstat(recordPath); !os.IsNotExist(err) {
		t.Fatalf("hired record remains after dismissal: %v", err)
	}
	if ignoreExit && !strings.Contains(string(data), "/quit") {
		t.Fatalf("native Gemini exit command missing: %q", data)
	}
}

func jsonUnmarshalRecord(data []byte, target *hiredPaneRecord) error {
	return json.Unmarshal(data, target)
}
