package hire

import (
	"os"
	"path/filepath"

	"github.com/alexpalyan/agent-office/internal/transcript"
)

// resolveClaudeState gives an explicit Zentty status precedence, then uses the
// transcript when Zentty has dropped the agent. A visible question remains
// authoritative over a completed transcript turn.
func resolveClaudeState(p *targetPane, screen string) bool {
	if p == nil || normalizeAgent(p.Agent) != "claude" {
		return false
	}
	if _, menu := parseScreen("claude", screen); menu {
		p.StateSource = "screen"
		return false
	}
	if p.RawAgentStatus != "" {
		p.StateSource = "zentty"
		return p.Status == "idle"
	}
	if p.SessionID == "" && p.HiredRecord {
		p.SessionID = sessionForPane(p.ID)
	}
	path, roots := claudeTranscriptPath(*p)
	if path == "" {
		p.StateSource = "screen"
		return false
	}
	p.StateSource = "transcript"
	if transcript.ClaudeLastTurnEndedAfter(path, roots, p.LastAnswerAt) {
		p.Status = "idle"
		return true
	}
	return false
}

func claudeTranscriptPath(p targetPane) (string, []string) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", nil
	}
	roots := []string{userHome}
	if p.TranscriptRoot != "" && p.TranscriptRoot != userHome {
		roots = append(roots, p.TranscriptRoot)
	}
	if p.TranscriptPath != "" && transcript.Exists(p.TranscriptPath, roots) {
		return p.TranscriptPath, roots
	}
	if p.SessionID == "" {
		return "", roots
	}
	paths, _ := filepath.Glob(filepath.Join(userHome, ".claude", "projects", "*", p.SessionID+".jsonl"))
	for _, path := range paths {
		if transcript.Exists(path, roots) {
			return path, roots
		}
	}
	return "", roots
}
