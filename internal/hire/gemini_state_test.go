package hire

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGeminiTranscriptStateTableAndLastReply(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	now := time.Now().UTC()
	menu := geminiPermissionThreeOptions
	tests := []struct {
		name   string
		rows   string
		age    time.Duration
		screen string
		want   geminiTurnState
		reply  string
	}{
		{name: "latest user is busy", rows: `{"id":"u1","type":"user","content":"synthetic task"}` + "\n", want: geminiBusy},
		{name: "scheduled call with menu waits", rows: `{"id":"g1","type":"gemini","content":"checking","toolCalls":[{"status":"scheduled"}]}` + "\n", screen: menu, want: geminiWaiting},
		{name: "scheduled call without menu stays busy", rows: `{"id":"g1","type":"gemini","toolCalls":[{"status":"scheduled"}]}` + "\n", want: geminiBusy},
		{name: "completed calls stay busy despite menu", rows: `{"id":"g1","type":"gemini","toolCalls":[{"status":"success"},{"status":"error"}]}` + "\n", screen: menu, want: geminiBusy},
		{name: "settled text after quiet period is idle", rows: `{"id":"g1","type":"gemini","content":"synthetic reply"}` + "\n", age: 3 * time.Second, want: geminiIdle, reply: "synthetic reply"},
		{name: "recent text is still busy", rows: `{"id":"g1","type":"gemini","content":"partial answer"}` + "\n", age: time.Second, want: geminiBusy, reply: "partial answer"},
		{name: "cancelled info is idle without stale reply", rows: `{"id":"g1","type":"gemini","content":"previous reply"}` + "\n" + `{"id":"i1","type":"info","content":"Request cancelled."}` + "\n", age: time.Second, want: geminiIdle},
		{name: "last cancelled call is idle without stale reply", rows: `{"id":"g0","type":"gemini","content":"previous reply"}` + "\n" + `{"id":"g1","type":"gemini","toolCalls":[{"status":"cancelled"}]}` + "\n", age: time.Second, want: geminiIdle},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := writeGeminiHireTranscript(t, home, tc.rows)
			modified := now.Add(-tc.age)
			if err := os.Chtimes(path, modified, modified); err != nil {
				t.Fatal(err)
			}
			state, reply, ok := geminiTranscriptSnapshot(path, tc.screen, now, time.Time{})
			if !ok || state != tc.want || reply != tc.reply {
				t.Fatalf("snapshot=(%q,%q,%t), want (%q,%q,true)", state, reply, ok, tc.want, tc.reply)
			}
		})
	}
}

func TestGeminiTranscriptFoldsByIDAndIgnoresHeaderPatches(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rows := strings.Join([]string{
		`{"sessionId":"synthetic","kind":"main"}`,
		`{"$set":{"lastUpdated":"synthetic"}}`,
		`{"id":"g1","type":"gemini","content":"still waiting","toolCalls":[{"status":"scheduled"}]}`,
		`{"$patch":{"updates":[{"id":"g1"}]}}`,
		`{"id":"g1","type":"gemini","content":"permission cancelled","toolCalls":[{"status":"cancelled"}]}`,
	}, "\n") + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	state, _, ok := geminiTranscriptSnapshot(path, geminiPermissionThreeOptions, time.Now().UTC(), time.Time{})
	if !ok || state != geminiIdle {
		t.Fatalf("folded state=(%q,%t), want idle", state, ok)
	}
}

func TestGeminiTranscriptIdleMustBeNewerThanLastAnswer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	now := time.Now().UTC()
	for _, tc := range []struct {
		name       string
		rows       string
		modified   time.Time
		lastAnswer time.Time
		want       geminiTurnState
	}{
		{name: "stale completed reply stays busy", rows: `{"id":"g1","type":"gemini","content":"old reply"}` + "\n", modified: now.Add(-3 * time.Second), lastAnswer: now.Add(-time.Second), want: geminiBusy},
		{name: "new completed reply becomes idle", rows: `{"id":"g1","type":"gemini","content":"new reply"}` + "\n", modified: now.Add(-3 * time.Second), lastAnswer: now.Add(-4 * time.Second), want: geminiIdle},
		{name: "stale cancellation stays busy", rows: `{"id":"g1","type":"gemini","toolCalls":[{"status":"cancelled"}]}` + "\n", modified: now.Add(-3 * time.Second), lastAnswer: now.Add(-time.Second), want: geminiBusy},
		{name: "cancellation after answer becomes idle", rows: `{"id":"g1","type":"gemini","toolCalls":[{"status":"cancelled"}]}` + "\n", modified: now.Add(-500 * time.Millisecond), lastAnswer: now.Add(-time.Second), want: geminiIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeGeminiHireTranscript(t, home, tc.rows)
			if err := os.Chtimes(path, tc.modified, tc.modified); err != nil {
				t.Fatal(err)
			}
			state, _, ok := geminiTranscriptSnapshot(path, "", now, tc.lastAnswer)
			if !ok || state != tc.want {
				t.Fatalf("state=(%q,%t), want (%q,true)", state, ok, tc.want)
			}
		})
	}
}

func TestGeminiTranscriptIgnoresFreshSetMtimeForOldTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	now := time.Now().UTC()
	turnAt := now.Add(-3 * time.Second).Format(time.RFC3339Nano)
	rows := `{"id":"g1","type":"gemini","timestamp":"` + turnAt + `","content":"old reply"}` + "\n" + `{"$set":{"lastUpdated":"fresh metadata"}}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	state, _, ok := geminiTranscriptSnapshot(path, "", now, now.Add(-time.Second))
	if !ok || state != geminiBusy {
		t.Fatalf("old turn plus fresh file mtime state=(%q,%t), want running", state, ok)
	}
}

func TestGeminiAskUserScheduledAndSettled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	now := time.Now().UTC()
	rows := `{"id":"g1","type":"gemini","toolCalls":[{"id":"ask_user__call_7","name":"ask_user","status":"scheduled","args":{"questions":[{"question":"Choose","options":[{"label":"A","description":"first"},{"label":"B"}]}]}}]}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	state, _, ok := geminiTranscriptSnapshot(path, "", now, time.Time{})
	if !ok || state != geminiBusy {
		t.Fatalf("fresh scheduled call without window=(%q,%t), want busy", state, ok)
	}
	window := "╭─────────────╮\n│ Answer Questions │\n│ Choose │\n│ ● 1. A │\n│  2. B │\n╰─────────────╯"
	state, _, ok = geminiTranscriptSnapshot(path, window, now, time.Time{})
	if !ok || state != geminiWaiting {
		t.Fatalf("scheduled call with window=(%q,%t), want waiting", state, ok)
	}
	old := now.Add(-6 * time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	state, _, ok = geminiTranscriptSnapshot(path, "", now, time.Time{})
	if !ok || state != geminiWaiting {
		t.Fatalf("stale scheduled call without window=(%q,%t), want waiting", state, ok)
	}
	prompt, ok := geminiAskUserPrompt(path)
	if !ok || prompt.Question != "Choose" || len(prompt.Options) != 3 || prompt.Options[0].Label != "A — first" || !prompt.Options[2].Text || prompt.IDSource != "ask_user__call_7" {
		t.Fatalf("prompt=%+v ok=%t", prompt, ok)
	}
	rows = strings.Replace(rows, `"scheduled"`, `"success"`, 1)
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	state, _, ok = geminiTranscriptSnapshot(path, "", now, time.Time{})
	if !ok || state == geminiWaiting {
		t.Fatalf("settled ask_user state=(%q,%t)", state, ok)
	}
}

func TestGeminiAskUserScreenAndSelection(t *testing.T) {
	screen := geminiAskWindow("Choose one", "● 1. Alpha\n  2. Beta")
	p := parseGeminiAskUserScreen(screen, "call-id")
	if len(p.Options) != 3 || p.Selected != 0 || !p.Options[2].Text {
		t.Fatalf("parsed=%+v", p)
	}
	resolved, ok := resolveGeminiAskUserPrompt("", screen)
	if !ok || resolved.Selected != 0 || resolved.IDSource == "" {
		t.Fatalf("resolved=%+v ok=%t", resolved, ok)
	}
}

func TestGeminiTrustMenuTakesPriorityAndAskUserReturnsAfterItCloses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rows := `{"id":"g1","type":"gemini","toolCalls":[{"id":"ask_user__call_trust","name":"ask_user","status":"scheduled","args":{"questions":[{"question":"Which animal?","options":[{"label":"Cat"},{"label":"Dog"}]}]}}]}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	if state, _, ok := geminiTranscriptSnapshot(path, geminiTrustFolderMenu, time.Now().UTC(), time.Time{}); !ok || state != geminiWaiting {
		t.Fatalf("trust state=(%q,%t), want waiting", state, ok)
	}
	trust, ok := resolveGeminiAskUserPrompt(path, geminiTrustFolderMenu)
	if !ok || trust.Question != "Do you trust the files in this folder?" || len(trust.Options) != 3 {
		t.Fatalf("trust prompt=%#v ok=%t", trust, ok)
	}
	question, ok := resolveGeminiAskUserPrompt(path, "Answer Questions\nWhich animal?\n● 1. Cat\n  2. Dog\n  Enter to select")
	if !ok || question.Question != "Which animal?" || len(question.Options) != 3 {
		t.Fatalf("ask_user prompt after trust disappeared=%#v ok=%t", question, ok)
	}
}

func TestGeminiAskUserSelectsVisibleQuestionAndRejectsUnknown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rows := `{"id":"g1","type":"gemini","toolCalls":[{"id":"ask_user__call_multi","name":"ask_user","status":"scheduled","args":{"questions":[{"question":"First question?","options":[{"label":"Red"}]},{"question":"Second question?","options":[{"label":"Blue"},{"label":"Green"}]}]}}]}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	p, ok := resolveGeminiAskUserPrompt(path, geminiAskWindow("Second question?", "● 1. Blue\n  2. Green"))
	if !ok || p.Question != "Second question?" || len(p.Options) != 3 || p.IDSource != "ask_user__call_multi#1" {
		t.Fatalf("second prompt=%+v ok=%t", p, ok)
	}
	unknown, ok := resolveGeminiAskUserPrompt(path, geminiAskWindow("Unrecognized question", "● 1. Unknown"))
	if !ok || unknown.Question != "Unrecognized question" || len(unknown.Options) < 1 || unknown.Options[0].Label != "Unknown" {
		t.Fatalf("unknown prompt=%+v ok=%t", unknown, ok)
	}
}

func geminiAskWindow(question, options string) string {
	return "╭────────────────────────────╮\n│ Answer Questions           │\n│ ← □ First │ □ Second →     │\n│ " + question + "           │\n│ " + strings.ReplaceAll(options, "\n", "\n│ ") + " │\n│ Enter to select            │\n╰────────────────────────────╯"
}

const geminiAskReviewWindow = `╭──────────────────────────────────────────╮
│ ← ✓ Size │ ✓ Shape │ ≡ Review →         │
│ Review your answers:                     │
│ Size → Large                             │
│ Shape → Circle                           │
│ Enter to submit · Tab/Shift+Tab to edit answers · Esc to cancel │
╰──────────────────────────────────────────╯`

func TestGeminiAskUserReviewIsSubmitPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rows := `{"id":"g1","type":"gemini","toolCalls":[{"id":"ask_user__review","name":"ask_user","status":"scheduled","args":{"questions":[{"question":"Size?","options":[{"label":"Large"}]},{"question":"Shape?","options":[{"label":"Circle"}]}]}}]}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	p, ok := resolveGeminiAskUserPrompt(path, geminiAskReviewWindow)
	if !ok || p.Question != "Review your answers:\nSize → Large\nShape → Circle" || len(p.Options) != 1 || p.Options[0].N != 1 || p.Options[0].Label != "Submit" || p.Selected != 0 || p.IDSource != "ask_user__review#review" {
		t.Fatalf("review prompt=%#v ok=%t", p, ok)
	}
	state, _, known := geminiTranscriptSnapshot(path, geminiAskReviewWindow, time.Now(), time.Time{})
	if !known || state != geminiWaiting {
		t.Fatalf("review state=(%q,%t), want waiting", state, known)
	}
}

func TestGeminiAskUserSkipsScrollMarkerAndMatchesMultipleQuestionText(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rows := `{"id":"g1","type":"gemini","toolCalls":[{"id":"ask_user__scroll_marker","name":"ask_user","status":"scheduled","args":{"questions":[{"question":"Which color?","options":[{"label":"Red"},{"label":"Blue"}]},{"question":"Which size?","options":[{"label":"Small"},{"label":"Large"}]}]}}]}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	screen := `Earlier task text mentions Which color? and Which size? and the option Red.
╭────────────────────────────────────╮
│ Answer Questions                   │
│ ← □ Color │ □ Size →               │
│ Which color?                       │
│ ▲                                  │
│   3. Green                         │
│ ● 4. Red                           │
│   5. Blue                          │
│ ▼                                  │
│ Enter to select                    │
╰────────────────────────────────────╯`
	p, ok := resolveGeminiAskUserPrompt(path, screen)
	if !ok || p.Question != "Which color?" || p.IDSource != "ask_user__scroll_marker#0" {
		t.Fatalf("visible prompt=%#v ok=%t", p, ok)
	}
	if len(p.Options) < 2 || p.Options[0].Label != "Red" || p.Options[1].Label != "Blue" {
		t.Fatalf("matched wrong prompt options: %#v", p.Options)
	}
}

func TestGeminiAskUserSelectionUsesNumberFromScrolledWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rows := `{"id":"g1","type":"gemini","toolCalls":[{"id":"ask_user__call_window","name":"ask_user","status":"scheduled","args":{"questions":[{"question":"Pick one?","options":[{"label":"A"},{"label":"B"},{"label":"C"},{"label":"D"},{"label":"E"}]}]}}]}` + "\n"
	path := writeGeminiHireTranscript(t, home, rows)
	for _, tc := range []struct {
		name     string
		selected int
		want     int
	}{
		{name: "fourth option", selected: 4, want: 3},
		{name: "fifth option", selected: 5, want: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names := []string{"", "", "", "D", "E"}
			screen := geminiAskWindow("Pick one?", "  3. C\n  4. D\n● "+strconv.Itoa(tc.selected)+". "+names[tc.selected-1]+"\n▼")
			p, ok := resolveGeminiAskUserPrompt(path, screen)
			if !ok || p.Selected != tc.want {
				t.Fatalf("prompt selected=%d ok=%t, want selected=%d; prompt=%+v", p.Selected, ok, tc.want, p)
			}
		})
	}
}

func TestGeminiAskUserScreenDoesNotInventCustomOptionForScrolledWindow(t *testing.T) {
	p := parseGeminiAskUserScreen("Answer Questions\nPick one?\n  3. C\n  4. D\n● 5. E\n▼\n  Enter to select", "call")
	if len(p.Options) != 3 || p.Options[0].N != 3 || p.Options[2].N != 5 {
		t.Fatalf("scrolled options=%+v, want only visible options 3–5", p.Options)
	}
}

func TestGeminiAskUserUsesLastWindowAndLocalMoreOptionsMarker(t *testing.T) {
	screen := "Answer Questions\nOld question\n● 1. Old\n▼\nEnter to select\n" +
		"Answer Questions\nCurrent question\n● 1. Fresh\nEnter to select"
	p := parseGeminiAskUserScreen(screen, "call")
	if p.Question != "Current question" || len(p.Options) != 2 || !p.Options[1].Text {
		t.Fatalf("parsed last window=%+v", p)
	}
}

func TestGeminiAskUserScreenCustomOptionIsNotDuplicated(t *testing.T) {
	p := parseGeminiAskUserScreen("Answer Questions\nChoose\n● 1. Alpha\n  2. Enter a custom value\n  Enter to select", "call")
	if len(p.Options) != 2 || !p.Options[1].Text {
		t.Fatalf("custom options=%+v", p.Options)
	}
}

func TestGeminiTranscriptMalformedFallsBackAndLastReplyNeverUsesScreen(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := writeGeminiHireTranscript(t, home, "not-json\n")
	if _, _, ok := geminiTranscriptSnapshot(path, geminiPermissionThreeOptions, time.Now().UTC(), time.Time{}); ok {
		t.Fatal("malformed transcript was treated as authoritative")
	}
	p := targetPane{Agent: "gemini", TranscriptPath: path}
	if got := lastReply(p, "Gemini footer workspace branch sandbox /model"); got != "" {
		t.Fatalf("lastReply used screen for unparsed Gemini transcript: %q", got)
	}
	if got := lastReply(targetPane{Agent: "gemini"}, "Gemini footer workspace branch sandbox /model"); got != "" {
		t.Fatalf("lastReply used footer without transcript: %q", got)
	}
}

func TestGeminiScreenFallbackClassifiesSyntheticStates(t *testing.T) {
	tests := []struct {
		name   string
		screen string
		want   geminiTurnState
	}{
		{name: "permission menu", screen: geminiPermissionThreeOptions, want: geminiWaiting},
		{name: "empty composer", screen: ">   Type your message or @file\nworkspace /work branch main sandbox default /model", want: geminiIdle},
		{name: "composer has text", screen: "> draft answer", want: geminiComposer},
		{name: "queued", screen: "Queued (press ↑ to edit):\n> Type your message", want: geminiBusy},
		{name: "spinner", screen: "⠋ Working\n> Type your message", want: geminiBusy},
		{name: "shell prompt", screen: "$", want: geminiExited},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := geminiScreenState(tc.screen); got != tc.want {
				t.Fatalf("state=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestGeminiAgentPIDDeterminesExit(t *testing.T) {
	if geminiAgentExited(targetPane{AgentPID: os.Getpid()}) {
		t.Fatal("current test process reported exited")
	}
	if !geminiAgentExited(targetPane{AgentPID: 1 << 30}) {
		t.Fatal("dead process reported alive")
	}
	if !geminiAgentExited(targetPane{}) {
		t.Fatal("missing Gemini agentPid reported alive")
	}
}

func writeGeminiHireTranscript(t *testing.T, home, rows string) string {
	t.Helper()
	dir := filepath.Join(home, ".gemini", "tmp", "synthetic-project", "chats")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session-synthetic.jsonl")
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
