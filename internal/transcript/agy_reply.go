package transcript

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	agyStateTailBytes = 4 * 1024 * 1024
	agyTaskMaxAge     = time.Hour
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
	raw, ok := readAllowedTail(path, []string{root}, agyStateTailBytes)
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
	type backgroundTask struct {
		started time.Time
		maxAge  time.Duration
		active  bool
	}
	backgroundTasks := make(map[string]backgroundTask)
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
			if strings.EqualFold(current.Status, "RUNNING") {
				content := agyContentText(current.Content)
				if id := agyBackgroundTaskID(content); id != "" {
					started := current.CreatedAt
					if started.IsZero() {
						started = info.ModTime()
					}
					backgroundTasks[id] = backgroundTask{started: started, maxAge: agyBackgroundTaskMaxAge(content), active: true}
				}
			}
			if current.Type == "SYSTEM_MESSAGE" {
				message := agyContentText(current.Content)
				if id := agySystemSenderID(message); id != "" {
					task := backgroundTasks[id]
					task.active = false
					backgroundTasks[id] = task
				}
				if id := agyFinishedTaskID(message); id != "" {
					task := backgroundTasks[id]
					task.active = false
					backgroundTasks[id] = task
				}
			}
		}
	}
	if !found {
		return "", "", false
	}
	for _, task := range backgroundTasks {
		if task.active && time.Since(task.started) > task.maxAge {
			continue
		}
		if task.active {
			return "running", "", true
		}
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

func agyBackgroundTaskMaxAge(content string) time.Duration {
	const descriptionMarker = "task description:"
	lower := strings.ToLower(content)
	index := strings.Index(lower, descriptionMarker)
	if index < 0 {
		return agyTaskMaxAge
	}
	description := strings.TrimSpace(content[index+len(descriptionMarker):])
	descriptionLower := strings.ToLower(description)
	const timerMarker = "timer:"
	if !strings.HasPrefix(descriptionLower, timerMarker) {
		return agyTaskMaxAge
	}
	value := strings.TrimSpace(description[len(timerMarker):])
	if end := strings.IndexAny(value, ", \t\r\n"); end >= 0 {
		value = value[:end]
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return agyTaskMaxAge
	}
	return duration + time.Minute
}

func agyContentText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	return string(content)
}

func agyBackgroundTaskID(content string) string {
	const marker = "background task with task id:"
	lower := strings.ToLower(content)
	index := strings.Index(lower, marker)
	if index < 0 {
		return ""
	}
	value := strings.TrimSpace(content[index+len(marker):])
	if end := strings.IndexAny(value, " \t\r\n\"'"); end >= 0 {
		value = value[:end]
	}
	return value
}

func agyFinishedTaskID(content string) string {
	const marker = "task id \""
	lower := strings.ToLower(content)
	index := strings.Index(lower, marker)
	if index < 0 {
		return ""
	}
	value := content[index+len(marker):]
	end := strings.IndexByte(value, '"')
	if end < 0 {
		return ""
	}
	id := value[:end]
	trailer := strings.ToLower(strings.TrimSpace(value[end+1:]))
	if strings.HasPrefix(trailer, "finished") || strings.HasPrefix(trailer, "was canceled") {
		return id
	}
	return ""
}

func agySystemSenderID(content string) string {
	const marker = "sender="
	lower := strings.ToLower(content)
	index := strings.Index(lower, marker)
	if index < 0 {
		return ""
	}
	value := strings.TrimSpace(content[index+len(marker):])
	if end := strings.IndexAny(value, " \t\r\n"); end >= 0 {
		value = value[:end]
	}
	return value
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
