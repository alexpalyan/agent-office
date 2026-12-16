package hire

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/transcript"
)

type geminiTurnState string

const (
	geminiBusy     geminiTurnState = "busy"
	geminiWaiting  geminiTurnState = "waiting"
	geminiIdle     geminiTurnState = "idle"
	geminiExited   geminiTurnState = "exited"
	geminiComposer geminiTurnState = "composer-not-empty"
)

type geminiSessionRow struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []struct {
		Status string `json:"status"`
	} `json:"toolCalls"`
}

type foldedGeminiRow struct {
	row geminiSessionRow
	seq int
}

func geminiTranscriptSnapshot(path string, screen string, now time.Time) (geminiTurnState, string, bool) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", "", false
	}
	raw, modified, ok := transcript.ReadGeminiSessionTail(path, userHome)
	if !ok {
		return "", "", false
	}
	folded := make(map[string]foldedGeminiRow)
	for seq, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, `{"$set"`) || strings.HasPrefix(trimmed, `{"$patch"`) {
			continue
		}
		var row geminiSessionRow
		if json.Unmarshal([]byte(trimmed), &row) != nil || row.ID == "" {
			continue
		}
		switch row.Type {
		case "user", "gemini", "info":
			folded[row.ID] = foldedGeminiRow{row: row, seq: seq}
		}
	}
	ordered := make([]foldedGeminiRow, 0, len(folded))
	for _, row := range folded {
		ordered = append(ordered, row)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].seq < ordered[j].seq })
	if len(ordered) == 0 {
		return "", "", false
	}
	lastReply := ""
	last := ordered[len(ordered)-1].row
	if geminiRowIsCancelled(last) {
		return geminiIdle, "", true
	}
	for _, foldedRow := range ordered {
		if foldedRow.row.Type == "gemini" && len(foldedRow.row.ToolCalls) == 0 {
			lastReply = clampGeminiReply(geminiContentText(foldedRow.row.Content))
		}
	}
	switch last.Type {
	case "user":
		return geminiBusy, lastReply, true
	case "info":
		if strings.EqualFold(strings.TrimSpace(geminiContentText(last.Content)), "Request cancelled.") {
			return geminiIdle, lastReply, true
		}
		return "", lastReply, false
	case "gemini":
		if len(last.ToolCalls) == 0 {
			if !now.Before(modified) && now.Sub(modified) >= 2*time.Second {
				return geminiIdle, lastReply, true
			}
			return geminiBusy, lastReply, true
		}
		for _, call := range last.ToolCalls {
			if geminiToolPending(call.Status) {
				if _, menu := parseGeminiMenu(screen); menu {
					return geminiWaiting, lastReply, true
				}
				return geminiBusy, lastReply, true
			}
		}
		allSettled := true
		for _, call := range last.ToolCalls {
			status := strings.ToLower(call.Status)
			if status != "success" && status != "error" {
				allSettled = false
				break
			}
		}
		if allSettled {
			return geminiBusy, lastReply, true
		}
		return "", lastReply, false
	default:
		return "", lastReply, false
	}
}

func geminiRowIsCancelled(row geminiSessionRow) bool {
	if row.Type == "info" && strings.EqualFold(strings.TrimSpace(geminiContentText(row.Content)), "Request cancelled.") {
		return true
	}
	if row.Type == "gemini" && len(row.ToolCalls) > 0 && strings.EqualFold(row.ToolCalls[len(row.ToolCalls)-1].Status, "cancelled") {
		return true
	}
	return false
}

func geminiToolPending(status string) bool {
	switch strings.ToLower(status) {
	case "scheduled", "validating", "awaiting_approval", "executing":
		return true
	default:
		return false
	}
}

func geminiContentText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []map[string]any
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var out []string
	for _, part := range parts {
		if value, ok := part["text"].(string); ok {
			out = append(out, value)
		}
	}
	return strings.Join(out, "")
}

func clampGeminiReply(value string) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) > transcript.DefaultMaxChars {
		runes = runes[:transcript.DefaultMaxChars]
	}
	return string(runes)
}

func geminiScreenState(screen string) geminiTurnState {
	if _, ok := parseGeminiMenu(screen); ok {
		return geminiWaiting
	}
	lower := strings.ToLower(screen)
	if strings.Contains(lower, "waiting for mcp servers") || strings.Contains(lower, "queued (press") || strings.ContainsAny(screen, "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏◐◓◑◒") {
		return geminiBusy
	}
	lines := strings.Split(trimBlankEdges(screen), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		lowerLine := strings.ToLower(line)
		if strings.Contains(lowerLine, "type your message") {
			return geminiIdle
		}
		if strings.HasPrefix(line, ">") {
			if strings.TrimSpace(strings.TrimPrefix(line, ">")) == "" {
				return geminiIdle
			}
			return geminiComposer
		}
		if geminiScreenHasFooterLine(lowerLine) {
			continue
		}
		if !geminiScreenHasFooter(screen) && (line == "$" || line == "%" || line == "❯" || strings.HasPrefix(line, "$ ") || strings.HasPrefix(line, "% ") || strings.HasPrefix(line, "❯ ")) {
			return geminiExited
		}
		break
	}
	return geminiBusy
}

func geminiScreenHasFooter(screen string) bool {
	lower := strings.ToLower(screen)
	return strings.Contains(lower, "workspace ") && strings.Contains(lower, " branch ") && strings.Contains(lower, " sandbox ")
}

func geminiScreenHasFooterLine(lowerLine string) bool {
	return strings.Contains(lowerLine, "workspace ") && strings.Contains(lowerLine, " branch ") && strings.Contains(lowerLine, " sandbox ")
}

func geminiAgentExited(p targetPane) bool {
	return p.AgentPID <= 1 || !processIsAlive(p.AgentPID)
}
