package transcript

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// AgyCLITranscriptRoot returns the only root from which an AGY CLI transcript
// may be read for the current user.
func AgyCLITranscriptRoot(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "brain")
}

// LastAgyReply returns the last non-empty PLANNER_RESPONSE after the most
// recent USER_INPUT in this conversation's AGY CLI transcript. The path must
// be the ordinary transcript.jsonl file below the user's AGY brain directory.
func LastAgyReply(path, home string) string {
	root, info, ok := validatedAgyTranscript(path, home)
	if !ok {
		return ""
	}
	truncated := info.Size() > TailBytes
	raw, ok := readAllowedTail(path, []string{root}, TailBytes)
	if !ok {
		return ""
	}
	var reply string
	sawUserInput := false
	for _, line := range strings.Split(string(raw), "\n") {
		var row struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		switch row.Type {
		case "USER_INPUT":
			sawUserInput = true
			reply = ""
		case "PLANNER_RESPONSE":
			if strings.TrimSpace(row.Content) != "" {
				reply = strings.TrimSpace(row.Content)
			}
		}
	}
	if !sawUserInput && !truncated {
		return ""
	}
	return reply
}

// AgyTurnState resolves AGY CLI activity from its final transcript entry.
// A completion predating lastAnswerAt cannot make a freshly answered agent idle.
func AgyTurnState(path, home string, lastAnswerAt time.Time) (state, reply string, known bool) {
	root, info, ok := validatedAgyTranscript(path, home)
	if !ok {
		return "", "", false
	}
	raw, ok := readAllowedTail(path, []string{root}, TailBytes)
	if !ok {
		return "", "", false
	}
	type row struct {
		Type      string          `json:"type"`
		Status    string          `json:"status"`
		CreatedAt time.Time       `json:"created_at"`
		Content   json.RawMessage `json:"content"`
		ToolCalls json.RawMessage `json:"tool_calls"`
		ToolsAlt  json.RawMessage `json:"toolCalls"`
	}
	var last row
	var lastUserInput row
	hasUserInput := false
	found := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var current row
		if json.Unmarshal([]byte(line), &current) != nil {
			return "", "", false
		}
		if current.Type != "" {
			last, found = current, true
			if current.Type == "USER_INPUT" {
				lastUserInput, hasUserInput = current, true
			}
		}
	}
	if !found {
		return "", "", false
	}
	turnAt := info.ModTime()
	if !last.CreatedAt.IsZero() {
		turnAt = last.CreatedAt
	}
	lastAnswerAt = lastAnswerAt.UTC().Truncate(time.Second)
	if last.Type == "ERROR_MESSAGE" {
		if time.Since(turnAt) > time.Minute {
			return "idle", LastAgyReply(path, home), true
		}
		return "", "", false
	}
	answerAt := lastAnswerAt.UTC().Truncate(time.Second)
	if !answerAt.IsZero() {
		freshnessAt := turnAt
		if hasUserInput {
			if !lastUserInput.CreatedAt.IsZero() {
				freshnessAt = lastUserInput.CreatedAt
			} else if last.CreatedAt.IsZero() {
				freshnessAt = info.ModTime()
			}
		}
		if freshnessAt.Before(answerAt) {
			return "running", "", true
		}
	}
	if answerAt.IsZero() || !turnAt.Before(answerAt) {
		reply = LastAgyReply(path, home)
	}
	if strings.EqualFold(last.Status, "CANCELED") {
		return "idle", LastAgyReply(path, home), true
	}
	if last.Type != "PLANNER_RESPONSE" {
		return "running", reply, true
	}
	toolCalls := last.ToolCalls
	if len(toolCalls) == 0 {
		toolCalls = last.ToolsAlt
	}
	var calls []json.RawMessage
	if len(toolCalls) > 0 && json.Unmarshal(toolCalls, &calls) != nil {
		return "running", reply, true
	}
	if len(calls) > 0 || !strings.EqualFold(last.Status, "DONE") {
		return "running", reply, true
	}
	var content string
	if json.Unmarshal(last.Content, &content) != nil {
		return "running", reply, true
	}
	if strings.TrimSpace(content) != "" || time.Since(turnAt) > 5*time.Second {
		return "idle", reply, true
	}
	return "running", reply, true
}

func validatedAgyTranscript(path, home string) (string, os.FileInfo, bool) {
	root := AgyCLITranscriptRoot(home)
	name := filepath.Base(path)
	if root == "" || (name != "transcript.jsonl" && name != "transcript_full.jsonl") || !hasOnlyRegularAgyPath(path, root) {
		return "", nil, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, false
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, false
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, false
	}
	rel, err := filepath.Rel(realRoot, realPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", nil, false
	}
	return root, info, true
}

func hasOnlyRegularAgyPath(path, root string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	current := absRoot
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if i < len(parts)-1 && !info.IsDir() {
			return false
		}
	}
	return true
}

// WaitForAgyReply polls a transcript until a current-turn reply appears or
// ctx expires. Callers choose the time budget; the server keeps this off the
// hook response path.
func WaitForAgyReply(ctx context.Context, path, home string, interval time.Duration) string {
	if ctx == nil {
		ctx = context.Background()
	}
	if interval <= 0 {
		interval = 150 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if reply := LastAgyReply(path, home); reply != "" {
			return reply
		}
		select {
		case <-ctx.Done():
			return ""
		case <-ticker.C:
		}
	}
}
