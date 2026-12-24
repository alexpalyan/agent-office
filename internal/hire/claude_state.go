package hire

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/transcript"
)

// resolveClaudeState keeps the legacy helper shape while using the shared
// process -> screen -> transcript -> Zentty precedence for hired panes.
func resolveClaudeState(p *targetPane, screen string) bool {
	if p == nil || normalizeAgent(p.Agent) != "claude" {
		return false
	}
	resolveHiredAgentState(p, screen)
	return p.Status == "idle"
}

// resolveHiredAgentState resolves hired panes independently of Zentty's
// expiring agent badge. It returns the normalized state written to p.Status.
func resolveHiredAgentState(p *targetPane, screen string) string {
	if p == nil {
		return ""
	}
	if p.HiredRecord {
		if !processIsAlive(p.AgentPID) {
			p.StateSource, p.Status = "process", "exited"
			return p.Status
		}
	}
	if _, ok := parseScreen(p.Agent, screen); ok {
		p.StateSource, p.Status = "screen", "needs-input"
		return p.Status
	}
	if resolveCodexRunningScreen(p, screen) {
		return p.Status
	}
	if p.HiredRecord && normalizeAgent(p.Agent) == "codex" && codexIdleComposerVisible(screen) {
		p.StateSource, p.Status = "screen", "idle"
		return p.Status
	}
	if normalizeAgent(p.Agent) == "gemini" && parseGeminiAskUserScreen(screen, "").Options != nil {
		p.StateSource, p.Status = "screen", "needs-input"
		return p.Status
	}
	if normalizeAgent(p.Agent) == "claude" {
		if p.SessionID == "" && p.HiredRecord {
			p.SessionID = sessionForPane(p.ID)
		}
		if path, roots := claudeTranscriptPath(*p); path != "" {
			p.StateSource = "transcript"
			if transcript.ClaudeLastTurnEndedAfter(path, roots, p.LastAnswerAt) {
				p.Status = "idle"
			} else {
				p.Status = "running"
			}
			return p.Status
		}
	}
	if p.HiredRecord {
		switch normalizeAgent(p.Agent) {
		case "gemini":
			state, _, known := geminiTranscriptSnapshot(p.TranscriptPath, screen, time.Now().UTC(), p.LastAnswerAt)
			if known {
				p.StateSource = "transcript"
				switch state {
				case geminiIdle:
					p.Status = "idle"
				case geminiWaiting:
					p.Status = "needs-input"
				default:
					p.Status = "running"
				}
				return p.Status
			}
		case "codex":
			if p.SessionID == "" {
				p.SessionID = sessionForPane(p.ID)
			}
			path := p.CodexTranscriptPath
			roots := []string{}
			if path == "" {
				path, roots = codexTranscriptPath(p.SessionID)
				p.CodexTranscriptPath = path
			} else if home, err := os.UserHomeDir(); err == nil {
				roots = []string{filepath.Join(home, ".codex", "sessions")}
			}
			if path != "" {
				if state, known := transcript.CodexTurnStateAfter(path, roots, p.LastAnswerAt); known {
					p.StateSource, p.Status = "transcript", state
					return p.Status
				}
			}
		case "agy":
			if p.SessionID == "" {
				p.SessionID = sessionForPane(p.ID)
			}
			if home, err := os.UserHomeDir(); err == nil {
				if path := agyTranscriptPath(p.SessionID, home); path != "" {
					if state, _, known := transcript.AgyTurnState(path, home, p.LastAnswerAt); known {
						p.StateSource, p.Status = "transcript", state
						return p.Status
					}
				}
			}
		}
	}
	if p.RawAgentStatus != "" {
		p.StateSource = "zentty"
		return p.Status
	}
	if state := hiredScreenTurnState(p.Agent, screen); state != "" {
		p.StateSource, p.Status = "screen", state
		return state
	}
	p.StateSource = "zentty"
	return p.Status
}

func codexIdleComposerVisible(screen string) bool {
	kind := control.ParseCodexScreen(screen).Kind
	if kind == control.CodexScreenRunning || kind == control.CodexScreenInputWithText || kind == control.CodexScreenPermission || kind == control.CodexScreenComputerUse {
		return false
	}
	return kind == control.CodexScreenEmptyInput || kind == control.CodexScreenUnknown && !codexComposerNotEmpty(screen)
}

func resolveCodexRunningScreen(p *targetPane, screen string) bool {
	if p == nil || normalizeAgent(p.Agent) != "codex" || p.Status != "needs-input" {
		return false
	}
	if control.ParseCodexScreen(screen).Kind != control.CodexScreenRunning {
		return false
	}
	p.StateSource, p.Status = "screen", "running"
	return true
}

func agyTranscriptPath(sessionID, home string) string {
	conversation := strings.TrimPrefix(sessionID, "antigravity:")
	if home == "" || conversation == "" || conversation == "." || conversation == ".." || filepath.Base(conversation) != conversation {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "brain", conversation, ".system_generated", "logs", "transcript.jsonl")
}

func hiredScreenTurnState(agent, screen string) string {
	switch normalizeAgent(agent) {
	case "gemini":
		switch geminiScreenState(screen) {
		case geminiIdle:
			return "idle"
		case geminiBusy, geminiComposer:
			return "running"
		case geminiExited:
			return "exited"
		case geminiWaiting:
			return "needs-input"
		}
	case "claude":
		lower := strings.ToLower(screen)
		if strings.Contains(lower, "esc to cancel") || strings.Contains(lower, "enter to confirm") {
			if _, ok := parseScreen(agent, screen); ok {
				return "needs-input"
			}
		}
	}
	return ""
}

func codexTranscriptPath(sessionID string) (string, []string) {
	sessionID = strings.TrimPrefix(sessionID, "codex:")
	if sessionID == "" {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", nil
	}
	root := filepath.Join(home, ".codex", "sessions")
	var found string
	visited := 0
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		visited++
		if visited > 20000 {
			return filepath.SkipAll
		}
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "rollout-") && strings.HasSuffix(entry.Name(), "-"+sessionID+".jsonl") && transcript.Exists(path, []string{root}) {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found, []string{root}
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
