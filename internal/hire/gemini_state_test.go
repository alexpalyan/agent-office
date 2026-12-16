package hire

import (
	"os"
	"path/filepath"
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
			state, reply, ok := geminiTranscriptSnapshot(path, tc.screen, now)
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
	state, _, ok := geminiTranscriptSnapshot(path, geminiPermissionThreeOptions, time.Now().UTC())
	if !ok || state != geminiIdle {
		t.Fatalf("folded state=(%q,%t), want idle", state, ok)
	}
}

func TestGeminiTranscriptMalformedFallsBackAndLastReplyNeverUsesScreen(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := writeGeminiHireTranscript(t, home, "not-json\n")
	if _, _, ok := geminiTranscriptSnapshot(path, geminiPermissionThreeOptions, time.Now().UTC()); ok {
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
