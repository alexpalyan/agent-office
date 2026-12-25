package hire

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHiredClaudeResolverTracksOfficeInterruptLifecycle(t *testing.T) {
	home := t.TempDir()
	data, err := os.ReadFile(filepath.Join("..", "transcript", "testdata", "claude-office-interrupt.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	stopRow := `{"type":"system","timestamp":"2026-12-25T12:00:03Z","subtype":"informational","content":"Prompt dropped by a hook: Stopped from the office","promptSubmitEnding":{"ending":{"kind":"dropped_by_hook","reason":"Stopped from the office"},"promptKept":false}}` + "\n"
	withoutStop := []byte(strings.Replace(string(data), stopRow, "", 1))
	withNewPrompt := append(append([]byte(nil), data...), []byte(`{"type":"user","timestamp":"2026-12-25T12:00:04Z","message":{"content":"continue"}}`+"\n")...)
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{name: "office interrupt", data: data, want: "idle"},
		{name: "tool result without office interrupt", data: withoutStop, want: "running"},
		{name: "new user prompt after interrupt", data: withNewPrompt, want: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(home, "claude.jsonl")
			if err := os.WriteFile(path, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			p := targetPane{ID: testHiredPane, Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true, Status: "running", RawAgentStatus: "running", TranscriptPath: path, TranscriptRoot: home, LastAnswerAt: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
			if got := resolveHiredAgentState(&p, "old transcript screen"); got != tc.want || p.StateSource != "transcript" {
				t.Fatalf("state=%q source=%q; want transcript %s", got, p.StateSource, tc.want)
			}
		})
	}
}

func TestInterruptClaudeDoesNotTrustOldScreenText(t *testing.T) {
	p := &targetPane{Agent: "claude"}
	if interruptTurnEnded(p, "old output: [Request interrupted by user]", t.TempDir()) {
		t.Fatal("old Claude screen text was accepted without a fresh transcript row")
	}
}

func TestHiredClaudeResolverUsesOfficeInterruptWithoutTranscriptMarker(t *testing.T) {
	for _, tc := range []struct {
		name          string
		state         string
		lastPromptAt  int64
		interruptedAt int64
		want          string
	}{
		{name: "interrupt after last prompt", state: "idle", lastPromptAt: 100, interruptedAt: 200, want: "idle"},
		{name: "prompt after interrupt", state: "working", lastPromptAt: 300, interruptedAt: 200, want: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := targetPane{
				ID: testHiredPane, Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true,
				Status: "running", RawAgentStatus: "running", OfficeState: tc.state,
				OfficeStatus: "interrupted from the office", OfficePromptAt: tc.lastPromptAt,
				OfficeInterruptAt: tc.interruptedAt,
			}
			if got := resolveHiredAgentState(&p, "plain output"); got != tc.want || p.StateSource != "office" && tc.want == "idle" {
				t.Fatalf("state=%q source=%q; want %q", got, p.StateSource, tc.want)
			}
		})
	}
}
