package hire

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHiredClaudeResolverTreatsNewInterruptTranscriptAsIdle(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "claude.jsonl")
	data, err := os.ReadFile(filepath.Join("..", "transcript", "testdata", "claude-interrupted-tool-use.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	p := targetPane{ID: testHiredPane, Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true, Status: "running", RawAgentStatus: "running", TranscriptPath: path, TranscriptRoot: home, LastAnswerAt: time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)}
	if got := resolveHiredAgentState(&p, "old transcript screen"); got != "idle" || p.StateSource != "transcript" {
		t.Fatalf("state=%q source=%q; want transcript idle", got, p.StateSource)
	}
}

func TestInterruptClaudeDoesNotTrustOldScreenText(t *testing.T) {
	p := &targetPane{Agent: "claude"}
	if interruptTurnEnded(p, "old output: [Request interrupted by user]", t.TempDir()) {
		t.Fatal("old Claude screen text was accepted without a fresh transcript row")
	}
}
