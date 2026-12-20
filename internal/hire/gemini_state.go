package hire

import (
	"encoding/json"
	"os"
	"sort"
	"strconv"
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
	Timestamp time.Time       `json:"timestamp"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []struct {
		ID     string          `json:"id"`
		Name   string          `json:"name"`
		Status string          `json:"status"`
		Args   json.RawMessage `json:"args"`
	} `json:"toolCalls"`
}

type foldedGeminiRow struct {
	row geminiSessionRow
	seq int
}

func geminiTranscriptSnapshot(path string, screen string, now, lastAnswerAt time.Time) (geminiTurnState, string, bool) {
	if _, ok := parseGeminiTrustMenu(screen); ok {
		return geminiWaiting, "", true
	}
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
	turnAt := modified
	if !last.Timestamp.IsZero() {
		turnAt = last.Timestamp
	}
	transcriptAfterAnswer := lastAnswerAt.IsZero() || turnAt.After(lastAnswerAt)
	if geminiRowIsCancelled(last) {
		if !transcriptAfterAnswer {
			return geminiBusy, "", true
		}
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
			if !transcriptAfterAnswer {
				return geminiBusy, lastReply, true
			}
			return geminiIdle, lastReply, true
		}
		return "", lastReply, false
	case "gemini":
		if len(last.ToolCalls) == 0 {
			if transcriptAfterAnswer && !now.Before(turnAt) && now.Sub(turnAt) >= 2*time.Second {
				return geminiIdle, lastReply, true
			}
			return geminiBusy, lastReply, true
		}
		for _, call := range last.ToolCalls {
			if strings.EqualFold(call.Name, "ask_user") && strings.EqualFold(call.Status, "scheduled") {
				return geminiWaiting, lastReply, true
			}
			if geminiToolPending(call.Status) {
				if _, menu := parseGeminiScreenMenu(screen); menu {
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

func geminiAskUserPrompt(path string) (screenPrompt, bool) {
	_, prompts, ok := geminiAskUserPrompts(path)
	if !ok || len(prompts) == 0 {
		return screenPrompt{}, false
	}
	return prompts[0], true
}

func geminiAskUserPrompts(path string) (string, []screenPrompt, bool) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", nil, false
	}
	raw, _, ok := transcript.ReadGeminiSessionTail(path, userHome)
	if !ok {
		return "", nil, false
	}
	var latest geminiSessionRow
	for _, line := range strings.Split(string(raw), "\n") {
		var row geminiSessionRow
		if json.Unmarshal([]byte(line), &row) == nil && row.Type == "gemini" && row.ID != "" {
			latest = row
		}
	}
	for i := len(latest.ToolCalls) - 1; i >= 0; i-- {
		call := latest.ToolCalls[i]
		if !strings.EqualFold(call.Name, "ask_user") || !strings.EqualFold(call.Status, "scheduled") {
			continue
		}
		var args struct {
			Questions []struct {
				Question string `json:"question"`
				Options  []struct {
					Label       string `json:"label"`
					Description string `json:"description"`
				} `json:"options"`
			} `json:"questions"`
		}
		if json.Unmarshal(call.Args, &args) != nil || len(args.Questions) == 0 {
			return "", nil, false
		}
		prompts := make([]screenPrompt, 0, len(args.Questions))
		for i, q := range args.Questions {
			id := call.ID
			if len(args.Questions) > 1 {
				id += "#" + strconv.Itoa(i)
			}
			p := screenPrompt{Question: strings.TrimSpace(q.Question), Selected: -1, IDSource: id}
			for oi, opt := range q.Options {
				label := strings.TrimSpace(opt.Label)
				if d := strings.TrimSpace(opt.Description); d != "" {
					label += " — " + d
				}
				p.Options = append(p.Options, WaitOption{N: oi + 1, Label: label})
			}
			appendCustomValueOption(&p.Options)
			prompts = append(prompts, p)
		}
		return call.ID, prompts, true
	}
	return "", nil, false
}

func resolveGeminiAskUserPrompt(path, screen string) (screenPrompt, bool) {
	if p, ok := parseGeminiTrustMenu(screen); ok {
		return p, true
	}
	callID, prompts, ok := geminiAskUserPrompts(path)
	if ok && len(prompts) == 1 {
		p := prompts[0]
		if shown := parseGeminiAskUserScreen(screen, p.IDSource); len(shown.Options) > 0 {
			if shown.Selected >= 0 && shown.Selected < len(shown.Options) {
				selectedNumber := shown.Options[shown.Selected].N
				if selectedNumber > 0 && selectedNumber <= len(p.Options) {
					p.Selected = selectedNumber - 1
				}
			}
		}
		return p, true
	}
	if ok && len(prompts) > 1 {
		lower := strings.ToLower(strings.Join(strings.Fields(screen), " "))
		match := -1
		for i, p := range prompts {
			question := strings.ToLower(strings.Join(strings.Fields(p.Question), " "))
			matched := question != "" && strings.Contains(lower, question)
			if !matched {
				for _, opt := range p.Options {
					label := strings.ToLower(strings.TrimSpace(strings.SplitN(opt.Label, " — ", 2)[0]))
					if label != "" && strings.Contains(lower, label) {
						matched = true
						break
					}
				}
			}
			if matched {
				if match != -1 {
					return screenPrompt{Question: trimBlankEdges(screen), Options: []WaitOption{}, Selected: -1, IDSource: callID}, true
				}
				match = i
			}
		}
		if match < 0 {
			return screenPrompt{Question: trimBlankEdges(screen), Options: []WaitOption{}, Selected: -1, IDSource: callID}, true
		}
		p := prompts[match]
		p.IDSource = callID + "#" + strconv.Itoa(match)
		if shown := parseGeminiAskUserScreen(screen, p.IDSource); shown.Selected >= 0 && shown.Selected < len(shown.Options) {
			selectedNumber := shown.Options[shown.Selected].N
			if selectedNumber > 0 && selectedNumber <= len(p.Options) {
				p.Selected = selectedNumber - 1
			}
		}
		return p, true
	}
	p := parseGeminiAskUserScreen(screen, "")
	return p, len(p.Options) > 0
}

func appendCustomValueOption(options *[]WaitOption) {
	if len(*options) > 0 && strings.EqualFold(strings.TrimSpace((*options)[len(*options)-1].Label), "Enter a custom value") {
		(*options)[len(*options)-1].Text = true
		return
	}
	*options = append(*options, WaitOption{N: len(*options) + 1, Label: "Enter a custom value", Text: true})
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
	if _, ok := parseGeminiScreenMenu(screen); ok || parseGeminiAskUserScreen(screen, "").Options != nil {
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

func parseGeminiAskUserScreen(screen, id string) screenPrompt {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	start := -1
	for i, line := range lines {
		if strings.Contains(strings.ToLower(stripGeminiGutters(line)), "answer questions") {
			start = i
		}
	}
	if start < 0 {
		return screenPrompt{}
	}
	p := screenPrompt{Selected: -1, IDSource: id}
	var labels []string
	hasMoreOptions := false
	for i := start; i < len(lines); i++ {
		line := stripGeminiGutters(lines[i])
		if strings.Contains(strings.ToLower(line), "enter to select") {
			break
		}
		if strings.Contains(line, "▼") {
			hasMoreOptions = true
		}
		if opt, selected, ok := parseGeminiOption(line); ok {
			p.Options = append(p.Options, opt)
			if selected {
				p.Selected = len(p.Options) - 1
			}
			labels = append(labels, opt.Label)
			continue
		}
		trim := strings.TrimSpace(line)
		if trim != "" && i > start && p.Question == "" {
			p.Question = trim
		}
	}
	if len(p.Options) == 0 {
		return screenPrompt{}
	}
	if !hasMoreOptions {
		appendCustomValueOption(&p.Options)
	}
	if p.IDSource == "" {
		p.IDSource = p.Question + "\x00" + strings.Join(labels, "\x00")
	}
	return p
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
