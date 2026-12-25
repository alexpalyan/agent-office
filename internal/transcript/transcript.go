package transcript

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	TailBytes           = 256 * 1024
	CodexTailBytes      = 512 * 1024
	DefaultMaxEntries   = 8
	DefaultMaxChars     = 200
	InputMaxChars       = 120
	ClaudeReplyMaxBytes = 64 * 1024
)

// ReadClaudeLastReply returns all text from the last assistant turn in the
// main Claude transcript. Tool results and sidechains do not end a turn.
func ReadClaudeLastReply(path string, allowedRoots []string) string {
	raw, ok := readAllowedTail(path, allowedRoots, max(TailBytes, ClaudeReplyMaxBytes*4))
	if !ok {
		return ""
	}
	type block struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type row struct {
		Type        string `json:"type"`
		IsSidechain bool   `json:"isSidechain"`
		IsMeta      bool   `json:"isMeta"`
		StopReason  string `json:"stop_reason"`
		Message     struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	// Find the last real user message, then collect following assistant text.
	var selected []string
	for _, line := range strings.Split(string(raw), "\n") {
		var head struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &head) == nil && isClaudeUserPrompt(head.Type, head.IsSidechain, head.Message.Content) {
			selected = nil
		}
		var rec row
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Type != "assistant" || rec.IsSidechain || rec.IsMeta {
			continue
		}
		var blocks []block
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "text" && b.Text != "" {
				selected = append(selected, b.Text)
			}
		}
	}
	out := strings.Join(selected, "\n\n")
	if len(out) > ClaudeReplyMaxBytes {
		end := ClaudeReplyMaxBytes - len("…")
		for end > 0 && !utf8.ValidString(out[:end]) {
			end--
		}
		out = out[:end] + "…"
	}
	return out
}

func isClaudeUserPrompt(kind string, sidechain bool, content json.RawMessage) bool {
	if kind != "user" || sidechain {
		return false
	}
	var prompt string
	if json.Unmarshal(content, &prompt) == nil {
		return true
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		if block.Type != "tool_result" {
			return true
		}
	}
	return len(blocks) == 0
}

func isClaudeInterruptedTurn(content json.RawMessage) bool {
	isMarker := func(value string) bool {
		switch strings.TrimSpace(value) {
		case "[Request interrupted by user]", "[Request interrupted by user for tool use]":
			return true
		default:
			return false
		}
	}
	var text string
	if json.Unmarshal(content, &text) == nil {
		return isMarker(text)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		if block.Type == "text" && isMarker(block.Text) {
			return true
		}
	}
	return false
}

// ClaudeLastTurnEnded reports whether the latest main-chain transcript row
// ends the turn, either with assistant end_turn or a user interrupt marker.
func ClaudeLastTurnEnded(path string, allowedRoots []string) bool {
	return ClaudeLastTurnEndedAfter(path, allowedRoots, time.Time{})
}

// ClaudeLastTurnEndedAfter additionally requires end_turn to be newer than after.
func ClaudeLastTurnEndedAfter(path string, allowedRoots []string, after time.Time) bool {
	raw, ok := readAllowedTail(path, allowedRoots, max(TailBytes, ClaudeReplyMaxBytes*4))
	if !ok {
		return false
	}
	var lastType, lastStop string
	var lastSidechain bool
	for _, line := range strings.Split(string(raw), "\n") {
		var row struct {
			Type               string `json:"type"`
			Subtype            string `json:"subtype"`
			IsSidechain        bool   `json:"isSidechain"`
			IsMeta             bool   `json:"isMeta"`
			StopReason         string `json:"stop_reason"`
			Timestamp          string `json:"timestamp"`
			Content            string `json:"content"`
			PromptSubmitEnding struct {
				Ending struct {
					Kind   string `json:"kind"`
					Reason string `json:"reason"`
				} `json:"ending"`
			} `json:"promptSubmitEnding"`
			Message struct {
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		if row.Type == "system" && row.Subtype == "informational" && isClaudeOfficeStop(row.Content, row.PromptSubmitEnding.Ending.Kind, row.PromptSubmitEnding.Ending.Reason) {
			lastType, lastStop, lastSidechain = "assistant", "end_turn", false
			if after.After(time.Time{}) {
				parsed, err := time.Parse(time.RFC3339Nano, row.Timestamp)
				if err != nil || !parsed.After(after) {
					lastType, lastStop = "", ""
				}
			}
			continue
		}
		if row.Type == "user" && !row.IsSidechain && !row.IsMeta && isClaudeInterruptedTurn(row.Message.Content) {
			lastType, lastStop, lastSidechain = "assistant", "end_turn", false
			if after.After(time.Time{}) {
				parsed, err := time.Parse(time.RFC3339Nano, row.Timestamp)
				if err != nil || !parsed.After(after) {
					lastType, lastStop = "", ""
				}
			}
			continue
		}
		if row.IsSidechain || row.IsMeta || (row.Type == "user" && !isClaudeUserPrompt(row.Type, row.IsSidechain, row.Message.Content)) {
			continue
		}
		if row.Type == "assistant" {
			lastType, lastSidechain = row.Type, false
			lastStop = row.StopReason
			if lastStop == "" {
				lastStop = row.Message.StopReason
			}
		} else if row.Type == "user" && isClaudeUserPrompt(row.Type, row.IsSidechain, row.Message.Content) {
			lastType, lastStop = row.Type, ""
		} else {
			continue
		}
		if row.Type == "assistant" && after.After(time.Time{}) {
			parsed, err := time.Parse(time.RFC3339Nano, row.Timestamp)
			if err != nil || !parsed.After(after) {
				lastType, lastStop = "", ""
			}
		}
	}
	return lastType == "assistant" && !lastSidechain && lastStop == "end_turn"
}

func isClaudeOfficeStop(content, endingKind, endingReason string) bool {
	return endingKind == "dropped_by_hook" && endingReason == "Stopped from the office" || strings.Contains(content, "Prompt dropped by a hook: Stopped from the office")
}

// Source abstracts reading assistant transcript entries (local files or client satellite).
type Source interface {
	ReadTail(path string, allowedRoots []string, maxEntries int) []Entry
}

// ClientSource reads a transcript using the source CLI's JSONL format.
type ClientSource interface {
	ReadTailFor(path string, allowedRoots []string, client string, maxEntries int) []Entry
}

// LocalSource reads transcript JSONL files from the local filesystem.
type LocalSource struct{}

func (LocalSource) ReadTail(path string, allowedRoots []string, maxEntries int) []Entry {
	return ReadTail(path, allowedRoots, maxEntries)
}

func (LocalSource) ReadTailFor(path string, allowedRoots []string, client string, maxEntries int) []Entry {
	return ReadTailFor(path, allowedRoots, client, maxEntries)
}

// Entry is a line in the main agent's transcript section.
type Entry struct {
	ID    string   `json:"id,omitempty"`
	At    *int64   `json:"at"`
	Kind  string   `json:"kind,omitempty"`
	Text  string   `json:"text,omitempty"`
	Tool  string   `json:"tool,omitempty"`
	Tools []string `json:"tools,omitempty"`
	Input string   `json:"input,omitempty"`
}

// AsyncQuestion is a non-blocking Codex question emitted during a turn.
type AsyncQuestion struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

// CodexQuestion is an unanswered request_user_input_async item that belongs
// to the currently running Codex turn.
type CodexQuestion struct {
	QuestionID string   `json:"questionId"`
	Title      string   `json:"title"`
	Options    []string `json:"options"`
}

type codexQuestionCall struct {
	turnID    int
	questions []CodexQuestion
}

// ReadOpenCodexQuestions returns accepted request_user_input_async questions
// that have not been answered and whose turn is still running.
func ReadOpenCodexQuestions(path string, allowedRoots []string) []CodexQuestion {
	raw, ok := readAllowedTail(path, allowedRoots, CodexTailBytes)
	if !ok {
		return nil
	}
	var (
		turnID      int
		turnRunning bool
		calls       = make(map[string]codexQuestionCall)
		accepted    []codexQuestionCall
		answered    = make(map[string]bool)
	)
	for _, line := range strings.Split(string(raw), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		if row["type"] == "event_msg" {
			payload, _ := row["payload"].(map[string]any)
			kind, _ := payload["type"].(string)
			switch strings.ToLower(kind) {
			case "task_started", "turn_started":
				turnID++
				turnRunning = true
			case "task_complete", "task_completed", "turn_completed", "turn_aborted":
				turnRunning = false
			}
			if isCodexQuestionReplyEvent(payload) {
				for _, id := range codexQuestionReplyIDs(payload) {
					answered[id] = true
				}
			}
		}
		payload, _ := row["payload"].(map[string]any)
		if row["type"] == "response_item" && payload != nil {
			switch payload["type"] {
			case "function_call":
				if name, _ := payload["name"].(string); name == "request_user_input_async" && turnRunning {
					callID, _ := payload["call_id"].(string)
					if callID != "" {
						calls[callID] = codexQuestionCall{turnID: turnID, questions: parseCodexQuestionArguments(callID, payload["arguments"])}
					}
				}
			case "function_call_output":
				callID, _ := payload["call_id"].(string)
				call, exists := calls[callID]
				if exists && codexQuestionAccepted(payload["output"]) && len(call.questions) > 0 {
					accepted = append(accepted, call)
				}
			case "message":
				if payload["role"] == "user" {
					for _, id := range codexQuestionReplyIDs(payload) {
						answered[id] = true
					}
				}
			}
		}
	}
	if !turnRunning {
		return nil
	}
	var open []CodexQuestion
	for _, call := range accepted {
		if call.turnID != turnID {
			continue
		}
		for _, question := range call.questions {
			if !answered[question.QuestionID] {
				open = append(open, question)
			}
		}
	}
	return open
}

// CodexQuestionAnswered reports whether the rollout contains a confirmed user
// reply for the given request_user_input_async item.
func CodexQuestionAnswered(path string, allowedRoots []string, questionID string) bool {
	raw, ok := readAllowedTail(path, allowedRoots, CodexTailBytes)
	if !ok || questionID == "" {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		payload, _ := row["payload"].(map[string]any)
		if payload == nil {
			continue
		}
		if row["type"] == "response_item" && payload["type"] == "message" && payload["role"] == "user" || row["type"] == "event_msg" && isCodexQuestionReplyEvent(payload) {
			for _, id := range codexQuestionReplyIDs(payload) {
				if id == questionID {
					return true
				}
			}
		}
	}
	return false
}

func parseCodexQuestionArguments(callID string, raw any) []CodexQuestion {
	args, ok := raw.(string)
	if !ok || len(callID) > 200 {
		return nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &object) != nil || len(object) != 1 || object["questions"] == nil {
		return nil
	}
	var questions []struct {
		Title   string   `json:"title"`
		Options []string `json:"options"`
	}
	if json.Unmarshal(object["questions"], &questions) != nil {
		return nil
	}
	if len(questions) > 100 {
		questions = questions[:100]
	}
	out := make([]CodexQuestion, 0, len(questions))
	for index, question := range questions {
		title := strings.TrimSpace(question.Title)
		if title == "" {
			continue
		}
		id, _ := json.Marshal([]any{"request_user_input_async", callID, index})
		options := make([]string, 0, len(question.Options))
		for _, option := range question.Options {
			if len(options) >= 100 {
				break
			}
			if option = strings.TrimSpace(option); option != "" {
				options = append(options, option)
			}
		}
		clamped := clampAsyncQuestion(AsyncQuestion{Question: title, Options: options}, 2000)
		out = append(out, CodexQuestion{QuestionID: string(id), Title: clamped.Question, Options: clamped.Options})
	}
	return out
}

func codexQuestionAccepted(raw any) bool {
	var output map[string]any
	switch value := raw.(type) {
	case map[string]any:
		output = value
	case string:
		if json.Unmarshal([]byte(value), &output) != nil {
			return false
		}
	default:
		return false
	}
	accepted, _ := output["accepted"].(bool)
	return accepted
}

func isCodexQuestionReplyEvent(payload map[string]any) bool {
	item, _ := payload["item"].(map[string]any)
	typ, _ := item["type"].(string)
	return strings.EqualFold(typ, "UserMessage") || strings.EqualFold(typ, "user_message")
}

func codexQuestionReplyIDs(value any) []string {
	var texts []string
	collectCodexText(value, &texts)
	const openTag, closeTag = "<send_user_message_question_reply>", "</send_user_message_question_reply>"
	var ids []string
	for _, text := range texts {
		start := strings.Index(text, openTag)
		if start < 0 {
			continue
		}
		start += len(openTag)
		end := strings.Index(text[start:], closeTag)
		if end < 0 {
			continue
		}
		var replies []struct {
			QuestionItemID string `json:"questionItemId"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(text[start:start+end])), &replies) == nil {
			for _, reply := range replies {
				if reply.QuestionItemID != "" {
					ids = append(ids, reply.QuestionItemID)
				}
			}
		}
	}
	return ids
}

func collectCodexText(value any, texts *[]string) {
	switch v := value.(type) {
	case string:
		*texts = append(*texts, v)
	case map[string]any:
		for _, child := range v {
			collectCodexText(child, texts)
		}
	case []any:
		for _, child := range v {
			collectCodexText(child, texts)
		}
	}
}

// ReadCodexAsyncQuestions returns structured async questions still newer than
// the last user message in a Codex rollout. It exposes only question text and
// choices, never the surrounding rollout data.
func ReadCodexAsyncQuestions(path string, allowedRoots []string, sinceAtMs int64) []AsyncQuestion {
	raw, ok := readAllowedTail(path, allowedRoots, CodexTailBytes)
	if !ok {
		return nil
	}
	var pending []AsyncQuestion
	for _, line := range strings.Split(string(raw), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		if isCodexUserMessage(row) {
			pending = nil
		}
		at := parseTime(row["timestamp"])
		fresh := sinceAtMs == 0 || at != nil && *at >= sinceAtMs
		walkCodexAsyncQuestions(row, &pending, fresh)
	}
	return clampAsyncQuestions(pending, 500)
}

// CodexTurnState reads turn lifecycle events from a rollout transcript. It
// returns known=false when the rollout has no recognized lifecycle marker.
func CodexTurnState(path string, allowedRoots []string) (state string, known bool) {
	return CodexTurnStateAfter(path, allowedRoots, time.Time{})
}

// CodexTurnStateAfter ignores lifecycle events at or before after. When an
// older completion exists but no newer event has landed, the state stays
// running so wait cannot reuse a previous turn's completion.
func CodexTurnStateAfter(path string, allowedRoots []string, after time.Time) (state string, known bool) {
	raw, fileSize, ok := readAllowedTailWithSize(path, allowedRoots, CodexTailBytes)
	if !ok {
		return "", false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		var row struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
			} `json:"payload"`
			Timestamp string `json:"timestamp"`
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Type != "event_msg" {
			continue
		}
		kind := strings.ToLower(row.Payload.Type)
		if kind != "task_started" && kind != "turn_started" && kind != "task_complete" && kind != "task_completed" && kind != "turn_completed" && kind != "turn_aborted" {
			continue
		}
		known = true
		if !after.IsZero() {
			at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
			if err != nil || !at.After(after) {
				continue
			}
		}
		switch kind {
		case "task_started", "turn_started":
			state, known = "running", true
		case "task_complete", "task_completed", "turn_completed", "turn_aborted":
			state, known = "idle", true
		}
	}
	if known && state == "" {
		state = "running"
	}
	if !known && fileSize > CodexTailBytes && hasCodexRolloutRow(raw) {
		return "running", true
	}
	return state, known
}

func hasCodexRolloutRow(raw []byte) bool {
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var row struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &row) == nil && row.Type != "" {
			return true
		}
	}
	return false
}

func isCodexUserMessage(row map[string]any) bool {
	if row["type"] != "response_item" {
		return false
	}
	payload, _ := row["payload"].(map[string]any)
	return payload != nil && payload["type"] == "message" && payload["role"] == "user"
}

func walkCodexAsyncQuestions(value any, pending *[]AsyncQuestion, fresh bool) {
	switch v := value.(type) {
	case map[string]any:
		delivery, _ := v["delivery"].(string)
		kind, _ := v["type"].(string)
		isAgentMessage := strings.EqualFold(kind, "agentMessage") || strings.EqualFold(kind, "agent_message")
		if fresh && isAgentMessage && strings.EqualFold(delivery, "async") {
			if questions, ok := v["questions"].([]any); ok {
				for _, rawQuestion := range questions {
					q, _ := rawQuestion.(map[string]any)
					if q == nil {
						continue
					}
					title, _ := q["title"].(string)
					if strings.TrimSpace(title) == "" {
						continue
					}
					item := AsyncQuestion{Question: strings.TrimSpace(title), Options: []string{}}
					if options, ok := q["options"].([]any); ok {
						for _, rawOption := range options {
							if option, ok := rawOption.(string); ok && strings.TrimSpace(option) != "" {
								item.Options = append(item.Options, strings.TrimSpace(option))
							}
						}
					}
					item = clampAsyncQuestion(item, 500)
					*pending = append(*pending, item)
				}
			}
		}
		for _, child := range v {
			walkCodexAsyncQuestions(child, pending, fresh)
		}
	case []any:
		for _, child := range v {
			walkCodexAsyncQuestions(child, pending, fresh)
		}
	}
}

func clampAsyncQuestion(q AsyncQuestion, limit int) AsyncQuestion {
	remaining := limit
	clamp := func(text string) string {
		runes := []rune(text)
		if len(runes) > remaining {
			runes = runes[:remaining]
		}
		remaining -= len(runes)
		return string(runes)
	}
	q.Question = clamp(q.Question)
	options := q.Options[:0]
	for _, option := range q.Options {
		if remaining <= 0 {
			break
		}
		options = append(options, clamp(option))
	}
	q.Options = options
	return q
}

func clampAsyncQuestions(questions []AsyncQuestion, limit int) []AsyncQuestion {
	remaining := limit
	var out []AsyncQuestion
	for _, q := range questions {
		if remaining <= 0 {
			break
		}
		q = clampAsyncQuestion(q, remaining)
		used := len([]rune(q.Question))
		for _, option := range q.Options {
			used += len([]rune(option))
		}
		remaining -= used
		out = append(out, q)
	}
	return out
}

// ReadTail reads Claude-formatted assistant entries for callers that do not
// identify the source CLI.
func ReadTail(path string, allowedRoots []string, maxEntries int) []Entry {
	return ReadTailFor(path, allowedRoots, "claude", maxEntries)
}

// ReadTailFor parses a bounded transcript tail in the selected CLI's format.
// The transcript must resolve to a regular file under one of allowedRoots.
func ReadTailFor(path string, allowedRoots []string, client string, maxEntries int) []Entry {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxEntries
	}
	limit := TailBytes
	if client == "codex" {
		limit = CodexTailBytes
	}
	raw, ok := readAllowedTail(path, allowedRoots, limit)
	if !ok {
		return nil
	}
	var entries []Entry
	switch client {
	case "codex":
		entries = scanCodex(string(raw))
	case "antigravity":
		entries = scanAgy(string(raw))
	default:
		entries = scanClaude(string(raw))
	}
	return visibleEntries(entries, maxEntries)
}

func visibleEntries(entries []Entry, maxEntries int) []Entry {
	// Keep assistant-authored content only. Some CLIs attach text to a tool
	// call message; retain that text as a normal spoken line.
	content := entries[:0]
	for _, entry := range entries {
		if entry.Kind == "tool" {
			if strings.TrimSpace(entry.Text) != "" {
				entry.Kind = "said"
				entry.Tool, entry.Input, entry.Tools = "", "", nil
				content = append(content, entry)
			}
			continue
		}
		if entry.Kind == "said" || entry.Kind == "thought" {
			content = append(content, entry)
		}
	}
	entries = content
	if len(entries) > maxEntries {
		entries = entries[len(entries)-maxEntries:]
	}
	return entries
}

// Exists reports whether a transcript is a readable regular file under an allowed root.
func Exists(path string, allowedRoots []string) bool {
	if path == "" || !strings.HasSuffix(path, ".jsonl") || !isUnderAnyRoot(path, allowedRoots) {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// LastAssistantModel returns the model on the last Claude assistant message
// in the allowed transcript tail. It never reads outside allowedRoots.
func LastAssistantModel(transcriptPath string, allowedRoots []string) string {
	raw, ok := readAllowedTail(transcriptPath, allowedRoots, TailBytes)
	if !ok {
		return ""
	}
	model := ""
	for _, line := range strings.Split(string(raw), "\n") {
		var row struct {
			Type    string `json:"type"`
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Type == "assistant" && row.Message.Model != "" && row.Message.Model != "<synthetic>" {
			model = clampLine(row.Message.Model, 80)
		}
	}
	return model
}

func readAllowedTail(path string, roots []string, maxBytes int) ([]byte, bool) {
	raw, _, ok := readAllowedTailWithSize(path, roots, maxBytes)
	return raw, ok
}

func readAllowedTailWithSize(path string, roots []string, maxBytes int) ([]byte, int64, bool) {
	if path == "" || !strings.HasSuffix(path, ".jsonl") || !isUnderAnyRoot(path, roots) {
		return nil, 0, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, 0, false
	}
	raw, err := readTail(f, st.Size(), maxBytes)
	return raw, st.Size(), err == nil
}

func readTail(f *os.File, size int64, maxBytes int) ([]byte, error) {
	offset := max(0, size-int64(maxBytes))
	raw, err := io.ReadAll(io.NewSectionReader(f, offset, size-offset))
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		if i := strings.IndexByte(string(raw), '\n'); i >= 0 {
			raw = raw[i+1:]
		} else {
			raw = nil
		}
	}
	return raw, nil
}

func scanClaude(raw string) []Entry {
	type block struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	type row struct {
		Type      string `json:"type"`
		Timestamp any    `json:"timestamp"`
		UUID      string `json:"uuid"`
		Message   struct {
			ID      string  `json:"id"`
			Content []block `json:"content"`
		} `json:"message"`
	}
	var order []string
	byID := map[string]*Entry{}
	for i, line := range strings.Split(raw, "\n") {
		var rec row
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Type != "assistant" || rec.Message.ID == "" && len(rec.Message.Content) == 0 {
			continue
		}
		id := rec.Message.ID
		if id == "" {
			id = rec.UUID
		}
		if id == "" {
			id = "line-" + itoa(i)
		}
		entry := byID[id]
		if entry == nil {
			entry = &Entry{ID: rec.Message.ID, At: parseTime(rec.Timestamp)}
			byID[id] = entry
			order = append(order, id)
		}
		for _, b := range rec.Message.Content {
			switch b.Type {
			case "text":
				appendText(entry, b.Text)
			case "tool_use":
				if b.Name != "" {
					entry.Tools = append(entry.Tools, b.Name)
					if entry.Tool == "" {
						entry.Tool = b.Name
						entry.Input = clampLine(summariseInput(b.Name, decodeJSON(b.Input)), InputMaxChars)
					}
					entry.Kind = "tool"
				}
			}
		}
	}
	var entries []Entry
	for _, id := range order {
		e := *byID[id]
		if len(e.Tools) > 0 {
			e.Text = clampLine(e.Text, DefaultMaxChars)
			entries = append(entries, e)
		} else if e.Text != "" {
			e.Kind = "said"
			e.Text = clampLine(e.Text, DefaultMaxChars)
			entries = append(entries, e)
		}
	}
	return entries
}

func scanCodex(raw string) []Entry {
	var entries []Entry
	for _, line := range strings.Split(raw, "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		payload, _ := rec["payload"].(map[string]any)
		if payload == nil || rec["type"] != "response_item" {
			continue
		}
		at := parseTime(rec["timestamp"])
		switch payload["type"] {
		case "message":
			if payload["role"] != "assistant" {
				continue
			}
			content, _ := payload["content"].([]any)
			var texts []string
			for _, rawBlock := range content {
				b, _ := rawBlock.(map[string]any)
				if b["type"] == "output_text" {
					if s, _ := b["text"].(string); strings.TrimSpace(s) != "" {
						texts = append(texts, s)
					}
				}
			}
			if len(texts) > 0 {
				entries = append(entries, Entry{At: at, Kind: "said", Text: clampLine(strings.Join(texts, " "), DefaultMaxChars)})
			}
		case "function_call", "custom_tool_call":
			name, _ := payload["name"].(string)
			if name == "" {
				continue
			}
			arg := payload["arguments"]
			if payload["type"] == "custom_tool_call" {
				arg = payload["input"]
			}
			input := ""
			if s, ok := arg.(string); ok {
				var decoded any
				if json.Unmarshal([]byte(s), &decoded) == nil {
					input = summariseInput(name, decoded)
				} else {
					input = s
				}
			} else {
				input = summariseInput(name, arg)
			}
			entries = append(entries, Entry{At: at, Kind: "tool", Tool: name, Tools: []string{name}, Input: clampLine(input, InputMaxChars)})
		}
	}
	return entries
}

func scanAgy(raw string) []Entry {
	type toolCall struct {
		Name string `json:"name"`
		Args any    `json:"args"`
	}
	var entries []Entry
	for _, line := range strings.Split(raw, "\n") {
		var rec struct {
			Type      string     `json:"type"`
			CreatedAt any        `json:"created_at"`
			Thinking  string     `json:"thinking"`
			Content   string     `json:"content"`
			ToolCalls []toolCall `json:"tool_calls"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Type != "PLANNER_RESPONSE" {
			continue
		}
		at := parseTime(rec.CreatedAt)
		if strings.TrimSpace(rec.Thinking) != "" {
			entries = append(entries, Entry{At: at, Kind: "thought", Text: clampLine(rec.Thinking, DefaultMaxChars)})
		}
		content := clampLine(rec.Content, DefaultMaxChars)
		if len(rec.ToolCalls) > 0 {
			tools := make([]string, 0, len(rec.ToolCalls))
			input := ""
			for _, call := range rec.ToolCalls {
				if call.Name == "" {
					continue
				}
				tools = append(tools, call.Name)
				if input == "" {
					input = clampLine(summariseInput(call.Name, call.Args), InputMaxChars)
				}
			}
			if len(tools) > 0 {
				entry := Entry{At: at, Kind: "tool", Tool: tools[0], Tools: tools, Input: input, Text: content}
				entries = append(entries, entry)
			}
		} else if content != "" {
			entries = append(entries, Entry{At: at, Kind: "said", Text: content})
		}
	}
	return entries
}

func appendText(entry *Entry, text string) {
	if text = strings.TrimSpace(text); text != "" {
		if entry.Text != "" {
			entry.Text += " "
		}
		entry.Text += text
	}
}

func decodeJSON(raw json.RawMessage) any {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return value
}

func summariseInput(name string, input any) string {
	m, _ := input.(map[string]any)
	if m == nil {
		if s, ok := input.(string); ok {
			return s
		}
		return ""
	}
	keys := map[string][]string{
		"Read": {"file_path", "notebook_path"}, "Write": {"file_path", "notebook_path"}, "Edit": {"file_path", "notebook_path"},
		"MultiEdit": {"file_path", "notebook_path"}, "NotebookEdit": {"file_path", "notebook_path"},
		"Bash": {"command", "description"}, "Grep": {"pattern"}, "Glob": {"pattern"},
		"Agent": {"description", "prompt"}, "Task": {"description", "prompt"},
		"WebFetch": {"url", "query"}, "WebSearch": {"url", "query"}, "Skill": {"skill"},
	}
	ordered := keys[name]
	if len(ordered) == 0 {
		ordered = []string{"CommandLine", "commandLine", "command", "cmd", "TargetFile", "targetFile", "AbsolutePath", "absolutePath", "file_path", "filePath", "path", "Path", "Url", "url", "Query", "query", "pattern", "SearchPath"}
	}
	for _, key := range ordered {
		if value, ok := m[key]; ok {
			if text := valueString(value); text != "" {
				return text
			}
		}
	}
	for _, value := range m {
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	if len(m) > 0 {
		if raw, err := json.Marshal(m); err == nil {
			return string(raw)
		}
	}
	return ""
}

func valueString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case nil:
		return ""
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func parseTime(value any) *int64 {
	var ms int64
	switch v := value.(type) {
	case float64:
		ms = int64(v)
	case string:
		parsed, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return nil
		}
		ms = parsed.UnixMilli()
	default:
		return nil
	}
	return &ms
}

func clampLine(text string, max int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > max {
		return string(runes[:max-1]) + "…"
	}
	return text
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [24]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func isUnderAnyRoot(candidate string, roots []string) bool {
	realCand, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return false
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(realRoot, realCand)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
