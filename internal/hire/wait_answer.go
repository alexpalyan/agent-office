package hire

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/transcript"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

type WaitOption struct {
	N     int    `json:"n"`
	Label string `json:"label"`
	Text  bool   `json:"text,omitempty"`
	Key   string `json:"-"`
}
type WaitResult struct {
	Event           string       `json:"event"`
	PaneID          string       `json:"paneId"`
	Agent           string       `json:"agent,omitempty"`
	TS              string       `json:"ts"`
	PromptID        string       `json:"promptId,omitempty"`
	Question        string       `json:"question,omitempty"`
	Command         string       `json:"command,omitempty"`
	Options         []WaitOption `json:"options,omitempty"`
	QuestionID      string       `json:"questionId,omitempty"`
	Title           string       `json:"title,omitempty"`
	QuestionOptions []string     `json:"-"`
	Blocking        *bool        `json:"-"`
	TurnRunning     bool         `json:"-"`
	LastReply       string       `json:"lastReply"`
	Screen          string       `json:"screen"`
}

func (r WaitResult) MarshalJSON() ([]byte, error) {
	type waitJSON struct {
		Event       string `json:"event"`
		PaneID      string `json:"paneId"`
		Agent       string `json:"agent,omitempty"`
		TS          string `json:"ts"`
		PromptID    string `json:"promptId,omitempty"`
		Question    string `json:"question,omitempty"`
		Command     string `json:"command,omitempty"`
		Options     any    `json:"options,omitempty"`
		QuestionID  string `json:"questionId,omitempty"`
		Title       string `json:"title,omitempty"`
		Blocking    *bool  `json:"blocking,omitempty"`
		TurnRunning bool   `json:"turnRunning,omitempty"`
		LastReply   string `json:"lastReply"`
		Screen      string `json:"screen"`
	}
	var options any
	if len(r.Options) > 0 {
		options = r.Options
	}
	if r.Event == "question" {
		options = r.QuestionOptions
	}
	return json.Marshal(waitJSON{Event: r.Event, PaneID: r.PaneID, Agent: r.Agent, TS: r.TS, PromptID: r.PromptID, Question: r.Question, Command: r.Command, Options: options, QuestionID: r.QuestionID, Title: r.Title, Blocking: r.Blocking, TurnRunning: r.TurnRunning, LastReply: r.LastReply, Screen: r.Screen})
}

type answerResult struct {
	Status     string `json:"status"`
	PaneID     string `json:"paneId"`
	PromptID   string `json:"promptId,omitempty"`
	QuestionID string `json:"questionId,omitempty"`
	Exited     bool   `json:"exited,omitempty"`
}

type AnswerResult = answerResult

type interruptResult struct {
	Status string `json:"status"`
	PaneID string `json:"paneId,omitempty"`
}

var errPaneExitedAfterAnswer = errors.New("pane-exited-after-answer")
var errPromptNotAnswered = errors.New("prompt-not-answered")

type ScreenError struct {
	Reason string
	Screen string
}

func (e *ScreenError) Error() string      { return e.Reason }
func (e *ScreenError) ScreenText() string { return e.Screen }

// PaneResolutionError reports a non-destructive pane lookup failure. FullPaneID
// is set only when a unique live pane matched a supplied prefix.
type PaneResolutionError struct {
	Reason     string
	FullPaneID string
}

func (e *PaneResolutionError) Error() string { return e.Reason }

type targetPane struct {
	ID                  string    `json:"id"`
	Worklane            string    `json:"worklaneID"`
	Title               string    `json:"title"`
	Token               string    `json:"controlToken"`
	Status              string    `json:"agentStatus"`
	Agent               string    `json:"agentTool"`
	SessionID           string    `json:"sessionId"`
	RawAgentTool        string    `json:"-"`
	RawAgentStatus      string    `json:"-"`
	HasRawTarget        bool      `json:"-"`
	AgentPID            int       `json:"-"`
	TranscriptPath      string    `json:"-"`
	TranscriptRoot      string    `json:"-"`
	HiredRecord         bool      `json:"-"`
	ResumePending       bool      `json:"-"`
	StateSource         string    `json:"-"`
	LastAnswerAt        time.Time `json:"-"`
	CodexTranscriptPath string    `json:"-"`
	OfficeState         string    `json:"-"`
	OfficeStatus        string    `json:"-"`
	OfficePromptAt      int64     `json:"-"`
	OfficeInterruptAt   int64     `json:"-"`
}
type eventRow struct {
	Type     string         `json:"type"`
	TS       string         `json:"ts"`
	PaneID   string         `json:"paneId"`
	Pane     map[string]any `json:"pane"`
	Data     map[string]any `json:"data"`
	Phase    string         `json:"phase"`
	Previous string         `json:"previous_phase"`
}
type screenPrompt struct {
	Question string
	Command  string
	Options  []WaitOption
	Selected int
	IDSource string
}

var geminiOptionPattern = regexp.MustCompile(`^\s*(●\s*)?([0-9]+)\.\s+(.+)$`)
var numberedPromptOptionPattern = regexp.MustCompile(`^([0-9]+)\.\s+(.+)$`)
var noAgentGracePeriod = 20 * time.Second
var codexPromptAnswerTimeout = 5 * time.Second

const promptSeparatorRunes = "╌╍─━═┄┅┈┉-‐‑‒–—―﹘﹣－_"

func validateTargetPane(p targetPane, worklaneID string) error {
	if p.Worklane != worklaneID {
		return errors.New("pane-not-in-worklane")
	}
	if strings.TrimSpace(p.Agent) == "" || p.Token == "" {
		return errors.New("no-agent")
	}
	return nil
}

func validPaneID(pane string) bool {
	return strings.HasPrefix(pane, "pn_") && len(pane) > len("pn_") && !strings.ContainsAny(pane, " \t\r\n")
}

var ErrWaitContinue = errors.New("wait-continue")

func eventPaneID(e eventRow) string {
	if e.PaneID != "" {
		return e.PaneID
	}
	for _, m := range []map[string]any{e.Pane, e.Data} {
		if m != nil {
			for _, k := range []string{"paneId", "paneID", "pane_id", "id"} {
				if v, ok := m[k].(string); ok && strings.HasPrefix(v, "pn_") {
					return v
				}
			}
		}
	}
	return ""
}
func parseEventRow(raw []byte) eventRow {
	var e eventRow
	_ = json.Unmarshal(raw, &e)
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if id := findPaneID(v); id != "" {
			e.PaneID = id
		}
	}
	return e
}
func findPaneID(v any) string {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			key := strings.ToLower(strings.ReplaceAll(k, "_", ""))
			if key == "paneid" || key == "pane" {
				if s, ok := val.(string); ok && strings.HasPrefix(s, "pn_") {
					return s
				}
			}
		}
		for _, val := range x {
			if id := findPaneID(val); id != "" {
				return id
			}
		}
	case []any:
		for _, val := range x {
			if id := findPaneID(val); id != "" {
				return id
			}
		}
	}
	return ""
}
func filterPaneEvents(raw string, paneID string) []eventRow {
	var out []eventRow
	s := bufio.NewScanner(strings.NewReader(raw))
	s.Buffer(make([]byte, 4096), 1<<20)
	for s.Scan() {
		e := parseEventRow(s.Bytes())
		if e.Type != "" && eventPaneID(e) == paneID {
			out = append(out, e)
		}
	}
	return out
}
func promptID(p screenPrompt) string {
	h := sha256.New()
	if p.IDSource != "" {
		_, _ = io.WriteString(h, p.IDSource)
		return hex.EncodeToString(h.Sum(nil)[:6])
	}
	_, _ = io.WriteString(h, p.Question)
	for _, o := range p.Options {
		_, _ = io.WriteString(h, "\x00"+o.Label+fmt.Sprint(o.Text))
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

func parseScreen(agent, screen string) (screenPrompt, bool) {
	agent = normalizeAgent(agent)
	trim := strings.TrimSpace(screen)
	lines := strings.Split(trim, "\n")
	if agent == "codex" {
		if p, ok := parseCodexTrustMenu(screen); ok {
			return p, true
		}
		m := control.ParseCodexModal(screen)
		if m == nil {
			m = control.ParseCodexMenu(screen)
		}
		if m != nil {
			p := screenPrompt{Question: m.Question, Selected: -1}
			for i, o := range m.Options {
				label := o.Label
				low := strings.ToLower(label)
				textOpt := strings.Contains(low, "tell codex") || strings.Contains(low, "what to do differently")
				p.Options = append(p.Options, WaitOption{N: i + 1, Label: label, Text: textOpt, Key: o.Key})
				if o.Selected {
					p.Selected = i
				}
			}
			if len(p.Options) == 0 {
				return p, true
			}
			for i, l := range strings.Split(screen, "\n") {
				if strings.Contains(strings.ToLower(l), "would you like to run the following command") {
					p.Command = codexCommand(strings.Split(screen, "\n")[i:])
					break
				}
			}
			return p, true
		}
		return screenPrompt{}, false
	}
	if agent == "gemini" {
		if p, ok := parseGeminiScreenMenu(screen); ok {
			return p, true
		}
	}
	if agent == "claude" {
		if p, ok := parseClaudePermissionMenu(screen); ok {
			return p, true
		}
		if p, ok := parseClaudeTrustMenu(screen); ok {
			return p, true
		}
	}
	if agent == "agy" || agent == "antigravity" {
		if p, ok := parseAgyTrustMenu(screen); ok {
			return p, true
		}
		if m := control.ParseAgyMenu(trim); m != nil {
			p := screenPrompt{Question: m.Question, Selected: -1}
			for i, o := range m.Options {
				p.Options = append(p.Options, WaitOption{N: i + 1, Label: o.Label})
				if o.Selected {
					p.Selected = i
				}
			}
			return p, true
		}
	}
	start := -1
	for i, l := range lines {
		if strings.Contains(strings.ToLower(strings.TrimSpace(l)), "ask ·") {
			start = i
		}
	}
	if start < 0 {
		for i, l := range lines {
			ll := strings.ToLower(strings.TrimSpace(l))
			if strings.Contains(ll, "would you like to run the following command") || strings.Contains(ll, "ask ·") || strings.Contains(ll, "askuserquestion") || strings.Contains(ll, "permission") || strings.Contains(ll, "needs your input") {
				start = i
			}
		}
	}
	if start < 0 {
		return screenPrompt{}, false
	}
	if agent == "claude" && claudeFallbackContainsConversation(lines, start) {
		return screenPrompt{}, false
	}
	question := strings.TrimSpace(lines[start])
	if strings.Contains(strings.ToLower(question), "ask ·") {
		for _, l := range lines[start+1:] {
			if strings.TrimSpace(l) != "" {
				x := strings.TrimSpace(l)
				if !(len(x) > 3 && x[0] >= '1' && x[0] <= '9' && x[1] == '.' && x[2] == ' ') {
					question = x
				}
				break
			}
		}
	} else {
		var contextLines []string
		for _, l := range lines[start:] {
			x := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "›>●❯ "))
			if len(x) > 3 && x[0] >= '1' && x[0] <= '9' && x[1] == '.' && x[2] == ' ' {
				break
			}
			if x != "" {
				contextLines = append(contextLines, x)
			}
		}
		if len(contextLines) > 0 {
			question = strings.Join(contextLines, "\n")
		}
	}
	opts := []WaitOption{}
	selected := -1
	for _, l := range lines[start+1:] {
		x := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "›>●❯ "))
		if len(x) > 3 && x[0] >= '1' && x[0] <= '9' && x[1] == '.' && x[2] == ' ' {
			label := strings.TrimSpace(x[3:])
			low := strings.ToLower(label)
			textOpt := strings.Contains(low, "other") || strings.Contains(low, "tell codex") || strings.Contains(low, "tell claude") || strings.Contains(low, "type something else") || strings.Contains(low, "type a different")
			opts = append(opts, WaitOption{N: int(x[0] - '0'), Label: label, Text: textOpt})
			if strings.HasPrefix(strings.TrimSpace(l), "›") || strings.HasPrefix(strings.TrimSpace(l), ">") || strings.HasPrefix(strings.TrimSpace(l), "●") || strings.HasPrefix(strings.TrimSpace(l), "❯") {
				selected = len(opts) - 1
			}
			continue
		}
		if len(opts) > 0 {
			low := strings.ToLower(x)
			if strings.Contains(low, "press enter") || strings.Contains(low, "to navigate") || strings.Contains(low, "esc to cancel") {
				break
			}
			continue
		}
	}
	if len(opts) == 0 {
		return screenPrompt{}, false
	}
	for _, l := range lines[start+1:] {
		low := strings.ToLower(l)
		if strings.Contains(low, "answered claude's questions") || strings.Contains(low, "answered codex's questions") {
			return screenPrompt{}, false
		}
	}
	command := codexCommand(lines[start:])
	return screenPrompt{Question: question, Command: command, Options: opts, Selected: selected}, true
}

func parseCodexTrustMenu(screen string) (screenPrompt, bool) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	accessAt, pathAt, questionAt, footerAt := -1, -1, -1, -1
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.EqualFold(line, "Folder access") && accessAt < 0 {
			accessAt = i
			continue
		}
		if accessAt >= 0 && pathAt < 0 && line != "" {
			pathAt = i
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "trust this folder?") {
			questionAt = i
		}
		if strings.Contains(strings.ToLower(line), "enter continue") && strings.Contains(strings.ToLower(line), "esc back") && strings.Contains(strings.ToLower(line), "quit") {
			footerAt = i
		}
	}
	if accessAt < 0 || pathAt <= accessAt || questionAt <= pathAt || footerAt <= questionAt {
		return screenPrompt{}, false
	}
	path := strings.TrimSpace(lines[pathAt])
	if path == "" {
		return screenPrompt{}, false
	}
	questionLines := make([]string, 0, footerAt-questionAt)
	options := make([]WaitOption, 0, 2)
	selected := -1
	for _, raw := range lines[questionAt:footerAt] {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		marker := strings.HasPrefix(line, "›") || strings.HasPrefix(line, "❯") || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "●")
		optionText := strings.TrimSpace(strings.TrimLeft(line, "›❯>● "))
		match := numberedPromptOptionPattern.FindStringSubmatch(optionText)
		if len(match) == 3 {
			n, err := strconv.Atoi(match[1])
			if err != nil || n < 1 || n > 2 {
				return screenPrompt{}, false
			}
			label := strings.TrimSpace(match[2])
			want := []string{"Trust and continue", "Back to Agent Command Center"}[n-1]
			if !strings.EqualFold(label, want) || len(options) != n-1 {
				return screenPrompt{}, false
			}
			options = append(options, WaitOption{N: n, Label: label})
			if marker {
				if selected >= 0 {
					return screenPrompt{}, false
				}
				selected = len(options) - 1
			}
			continue
		}
		if len(options) > 0 {
			return screenPrompt{}, false
		}
		questionLines = append(questionLines, line)
	}
	if len(options) != 2 || len(questionLines) < 2 || selected < 0 {
		return screenPrompt{}, false
	}
	question := strings.Join(questionLines, " ")
	return screenPrompt{
		Question: question,
		Options:  options,
		Selected: selected,
		IDSource: "codex-folder-access\x00" + path + "\x00" + question + "\x00" + options[0].Label + "\x00" + options[1].Label,
	}, true
}

func claudeFallbackContainsConversation(lines []string, start int) bool {
	for _, raw := range lines[start:] {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "⏺") {
			return true
		}
		if strings.HasPrefix(line, "❯") {
			option := strings.TrimSpace(strings.TrimLeft(line, "❯ "))
			if !numberedPromptOptionPattern.MatchString(option) {
				return true
			}
		}
	}
	return false
}

func parseAgyTrustMenu(screen string) (screenPrompt, bool) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	question, yes, no, footer := false, false, false, false
	selected := -1
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.EqualFold(line, "Do you trust the contents of this project?") {
			question = true
		}
		marker := strings.HasPrefix(line, ">") || strings.HasPrefix(line, "❯") || strings.HasPrefix(line, "›") || strings.HasPrefix(line, "●")
		label := strings.TrimSpace(strings.TrimLeft(line, ">❯›● "))
		switch {
		case strings.EqualFold(label, "Yes, I trust this folder"):
			yes = true
			if marker {
				selected = 0
			}
		case strings.EqualFold(label, "No, exit"):
			no = true
			if marker {
				selected = 1
			}
		}
		if strings.EqualFold(line, "↑/↓ Navigate · enter Confirm") {
			footer = true
		}
	}
	if !question || !yes || !no || !footer {
		return screenPrompt{}, false
	}
	p := screenPrompt{
		Question: "Do you trust the contents of this project?",
		Options:  []WaitOption{{N: 1, Label: "Yes, I trust this folder"}, {N: 2, Label: "No, exit"}},
		Selected: selected,
		IDSource: "agy-workspace-trust\x00Do you trust the contents of this project?\x00Yes, I trust this folder\x00No, exit",
	}
	return p, true
}

func parseClaudePermissionMenu(screen string) (screenPrompt, bool) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	start, questionAt, footer := -1, -1, -1
	for i, raw := range lines {
		line := strings.ToLower(strings.TrimSpace(raw))
		if line == "read file" || line == "bash command" {
			start = i
		}
		if start >= 0 && line == "do you want to proceed?" {
			questionAt = i
		}
		if questionAt >= 0 && strings.Contains(line, "tab to amend") && strings.Contains(line, "esc to cancel") {
			footer = i
			break
		}
	}
	if start < 0 || questionAt <= start || footer <= questionAt {
		return screenPrompt{}, false
	}

	var contextLines []string
	command := ""
	for _, raw := range lines[start:questionAt] {
		line := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(raw), "❯›>● "))
		if line == "" || isPromptSeparatorLine(line) {
			continue
		}
		contextLines = append(contextLines, line)
		if !strings.EqualFold(line, "run shell command") && !strings.EqualFold(line, "read file") && !strings.EqualFold(line, "bash command") {
			command = line
		}
	}
	contextLines = append(contextLines, strings.TrimSpace(lines[questionAt]))

	p := screenPrompt{Question: strings.Join(contextLines, "\n"), Command: command, Selected: -1}
	for _, raw := range lines[questionAt+1 : footer] {
		line := strings.TrimSpace(raw)
		selected := strings.HasPrefix(line, "❯") || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "›") || strings.HasPrefix(line, "●")
		line = strings.TrimSpace(strings.TrimLeft(line, "❯›>● "))
		match := numberedPromptOptionPattern.FindStringSubmatch(line)
		if len(match) != 3 {
			continue
		}
		n, err := strconv.Atoi(match[1])
		if err != nil || n < 1 {
			continue
		}
		p.Options = append(p.Options, WaitOption{N: n, Label: strings.TrimSpace(match[2])})
		if selected {
			p.Selected = len(p.Options) - 1
		}
	}
	if len(p.Options) < 2 || p.Command == "" {
		return screenPrompt{}, false
	}
	p.IDSource = p.Question
	for _, option := range p.Options {
		p.IDSource += "\x00" + option.Label
	}
	return p, true
}

func isPromptSeparatorLine(line string) bool {
	if line == "" {
		return false
	}
	for _, r := range line {
		if r != ' ' && !strings.ContainsRune(promptSeparatorRunes, r) {
			return false
		}
	}
	return true
}

func parseClaudeTrustMenu(screen string) (screenPrompt, bool) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	start := -1
	for i, line := range lines {
		if strings.Contains(strings.ToLower(line), "quick safety check:") {
			start = i
			break
		}
	}
	if start < 0 {
		return screenPrompt{}, false
	}
	p := screenPrompt{Selected: -1}
	var question []string
	for i := start; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		marker := strings.HasPrefix(line, "❯") || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "›")
		label := strings.TrimSpace(strings.TrimLeft(line, "❯>›● "))
		if strings.EqualFold(label, "No, exit") || strings.EqualFold(label, "Yes, I trust this folder") {
			p.Options = append(p.Options, WaitOption{N: len(p.Options) + 1, Label: label})
			if marker {
				p.Selected = len(p.Options) - 1
			}
			continue
		}
		if len(p.Options) > 0 {
			if strings.Contains(strings.ToLower(line), "enter to confirm") || strings.Contains(strings.ToLower(line), "esc to cancel") {
				break
			}
			continue
		}
		question = append(question, line)
	}
	if len(p.Options) != 2 {
		return screenPrompt{}, false
	}
	p.Question = strings.Join(question, " ")
	p.IDSource = p.Question + "\x00" + p.Options[0].Label + "\x00" + p.Options[1].Label
	return p, true
}

func stripGeminiGutters(line string) string {
	line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	for strings.HasPrefix(line, "│") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "│"))
	}
	for strings.HasSuffix(line, "│") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "│"))
	}
	return line
}

func parseGeminiOption(line string) (WaitOption, bool, bool) {
	m := geminiOptionPattern.FindStringSubmatch(line)
	if len(m) != 4 {
		return WaitOption{}, false, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return WaitOption{}, false, false
	}
	return WaitOption{N: n, Label: strings.TrimSpace(m[3])}, m[1] != "", true
}

func parseGeminiMenu(screen string) (screenPrompt, bool) {
	rawLines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	rows := make([]string, len(rawLines))
	for i, line := range rawLines {
		rows[i] = stripGeminiGutters(line)
	}
	anchor := -1
	for i := range rows {
		if strings.HasPrefix(rows[i], "Allow execution of [") {
			anchor = i
		}
	}
	if anchor < 0 {
		return screenPrompt{}, false
	}
	header := -1
	for i := 0; i < anchor; i++ {
		if strings.HasPrefix(rows[i], "? ") {
			header = i
		}
	}
	if header < 0 {
		return screenPrompt{}, false
	}
	outerClose := -1
	for i := anchor + 1; i < len(rows); i++ {
		if strings.HasPrefix(rows[i], "╰") {
			outerClose = i
			break
		}
	}
	if outerClose < 0 {
		return screenPrompt{}, false
	}
	innerOpen, innerClose := -1, -1
	for i := header + 1; i < anchor; i++ {
		if innerOpen < 0 && strings.HasPrefix(rows[i], "╭") {
			innerOpen = i
			continue
		}
		if innerOpen >= 0 && strings.HasPrefix(rows[i], "╰") {
			innerClose = i
		}
	}
	if innerOpen < 0 || innerClose < innerOpen {
		return screenPrompt{}, false
	}
	commands := geminiCommandBlock(rawLines, innerOpen, innerClose)
	var questionParts []string
	questionParts = append(questionParts, rows[header])
	var warning []string
	warningActive := false
	for i := innerClose + 1; i < anchor; i++ {
		line := strings.TrimSpace(rows[i])
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "⚠") || strings.HasPrefix(line, "Redirection detected.") {
			warningActive = true
		}
		if warningActive {
			warning = append(warning, line)
		}
	}
	if len(warning) > 0 {
		questionParts = append(questionParts, strings.Join(warning, " "))
	}
	questionParts = append(questionParts, rows[anchor])
	var opts []WaitOption
	selected := -1
	for i := anchor + 1; i < outerClose; i++ {
		option, isSelected, ok := parseGeminiOption(rows[i])
		if !ok {
			continue
		}
		opts = append(opts, option)
		if isSelected {
			selected = len(opts) - 1
		}
	}
	if len(opts) == 0 {
		return screenPrompt{}, false
	}
	idRows := make([]string, 0, outerClose-header+1)
	for i := header; i <= outerClose; i++ {
		line := strings.TrimRight(rawLines[i], " \t\r")
		if _, selected, ok := parseGeminiOption(rows[i]); ok && selected {
			line = strings.Replace(line, "●", " ", 1)
		}
		idRows = append(idRows, line)
	}
	return screenPrompt{
		Question: strings.Join(questionParts, " "),
		Command:  commands,
		Options:  opts,
		Selected: selected,
		IDSource: strings.Join(idRows, "\n"),
	}, true
}

func parseGeminiTrustMenu(screen string) (screenPrompt, bool) {
	rawLines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	rows := make([]string, len(rawLines))
	for i, line := range rawLines {
		rows[i] = stripGeminiGutters(line)
	}
	start := -1
	for i := range rows {
		if strings.HasPrefix(rows[i], "╭") {
			start = i
		}
	}
	if start < 0 {
		return screenPrompt{}, false
	}
	end := -1
	for i := start + 1; i < len(rows); i++ {
		if strings.HasPrefix(rows[i], "╰") {
			end = i
			break
		}
	}
	if end < 0 {
		return screenPrompt{}, false
	}
	for i := end + 1; i < len(rows); i++ {
		if strings.TrimSpace(rows[i]) != "" {
			return screenPrompt{}, false
		}
	}
	question, trustFolder, trustParent, dontTrust := false, false, false, false
	var options []WaitOption
	selected := -1
	idRows := make([]string, 0, end-start+1)
	for i := start; i <= end; i++ {
		line := strings.TrimSpace(rows[i])
		if strings.EqualFold(line, "Do you trust the files in this folder?") {
			question = true
			options = nil
			selected = -1
			trustFolder, trustParent, dontTrust = false, false, false
			continue
		}
		if !question {
			idLine := strings.TrimRight(rawLines[i], " \t\r")
			idRows = append(idRows, idLine)
			continue
		}
		option, isSelected, ok := parseGeminiOption(rows[i])
		if ok {
			label := strings.TrimSpace(option.Label)
			switch {
			case strings.HasPrefix(strings.ToLower(label), "trust folder ("):
				trustFolder = true
			case strings.HasPrefix(strings.ToLower(label), "trust parent folder ("):
				trustParent = true
			case strings.EqualFold(label, "Don't trust"):
				dontTrust = true
			}
			options = append(options, option)
			if isSelected {
				selected = len(options) - 1
			}
		}
		idLine := strings.TrimRight(rawLines[i], " \t\r")
		if ok && isSelected {
			idLine = strings.Replace(idLine, "●", " ", 1)
		}
		idRows = append(idRows, idLine)
	}
	if !question || !trustFolder || !trustParent || !dontTrust || len(options) != 3 {
		return screenPrompt{}, false
	}
	return screenPrompt{
		Question: "Do you trust the files in this folder?",
		Options:  options,
		Selected: selected,
		IDSource: strings.Join(idRows, "\n"),
	}, true
}

func parseGeminiScreenMenu(screen string) (screenPrompt, bool) {
	if p, ok := parseGeminiTrustMenu(screen); ok {
		return p, true
	}
	return parseGeminiMenu(screen)
}

func geminiCommandBlock(rows []string, open, close int) string {
	width := utf8.RuneCountInString(stripGeminiGutters(rows[open])) - 2
	commands := make([]string, 0, close-open-1)
	minIndent := int(^uint(0) >> 1)
	for i := open + 1; i < close; i++ {
		line := strings.TrimRight(geminiCommandLine(rows[i]), " \t\r")
		commands = append(commands, line)
		if strings.TrimSpace(line) != "" {
			indent := len(line) - len(strings.TrimLeft(line, " \t"))
			if indent < minIndent {
				minIndent = indent
			}
		}
	}
	if minIndent == int(^uint(0)>>1) {
		return ""
	}
	for i, line := range commands {
		if strings.TrimSpace(line) != "" {
			commands[i] = line[minIndent:]
		}
	}
	for len(commands) > 0 && strings.TrimSpace(commands[0]) == "" {
		commands = commands[1:]
	}
	for len(commands) > 0 && strings.TrimSpace(commands[len(commands)-1]) == "" {
		commands = commands[:len(commands)-1]
	}
	var output []string
	previousWidth := 0
	for _, line := range commands {
		if strings.TrimSpace(line) == "" {
			output = append(output, "")
			previousWidth = 0
			continue
		}
		if len(output) > 0 && strings.TrimSpace(output[len(output)-1]) != "" && width > 0 && previousWidth >= width-4 {
			output[len(output)-1] += " " + strings.TrimSpace(line)
		} else {
			output = append(output, line)
		}
		previousWidth = utf8.RuneCountInString(strings.TrimSpace(line))
	}
	return strings.Join(output, "\n")
}

func geminiCommandLine(raw string) string {
	line := strings.TrimSuffix(raw, "\r")
	left, right := strings.IndexRune(line, '│'), strings.LastIndex(line, "│")
	if left < 0 || right <= left {
		return line
	}
	content := line[left+len("│") : right]
	content = strings.TrimPrefix(content, " ") // outer frame padding
	content = strings.TrimSuffix(content, " ") // outer frame padding
	if strings.HasPrefix(content, "│") {
		content = content[len("│"):]
		content = strings.TrimPrefix(content, " ") // inner frame padding
		if strings.HasSuffix(content, "│") {
			content = strings.TrimSuffix(content, "│")
			content = strings.TrimSuffix(content, " ") // inner frame padding
		}
	}
	return content
}

func codexCommand(lines []string) string {
	var parts []string
	collect := false
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		optionLine := strings.TrimLeft(line, "›>●❯ ")
		if geminiOptionPattern.MatchString(optionLine) {
			break
		}
		if strings.HasPrefix(line, "$ ") {
			parts = append(parts, strings.TrimPrefix(line, "$ "))
			collect = true
		} else if collect && line != "" && !strings.HasPrefix(strings.ToLower(line), "press enter") {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, "\n")
}

func stablePromptWindow(screen string) string {
	var nonempty []string
	for _, line := range strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		line = strings.TrimRight(line, " \t\r")
		if strings.TrimSpace(line) != "" {
			nonempty = append(nonempty, line)
		}
	}
	if len(nonempty) > 15 {
		nonempty = nonempty[len(nonempty)-15:]
	}
	return strings.Join(nonempty, "\n")
}

func promptForScreen(agent, screen string, isWaiting bool) (screenPrompt, bool) {
	if p, ok := parseScreen(agent, screen); ok {
		return p, true
	}
	if !isWaiting {
		return screenPrompt{}, false
	}
	return screenPrompt{Question: trimBlankEdges(screen), Options: []WaitOption{}, Selected: -1, IDSource: stablePromptWindow(screen)}, true
}

func normalizeAgent(agent string) string {
	a := strings.ToLower(agent)
	if strings.Contains(a, "antigravity") || a == "agy" {
		return "agy"
	}
	if strings.Contains(a, "codex") {
		return "codex"
	}
	if strings.Contains(a, "claude") {
		return "claude"
	}
	if strings.Contains(a, "gemini") {
		return "gemini"
	}
	return a
}

func readTarget(ctx context.Context, cli, socket, wl, pane string) (targetPane, error) {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, cli, "list", "--include-control-token", "--json", "--worklane-id", wl, "panes")
	cmd.Env = zentty.CommandEnv(socket)
	b, e := cmd.Output()
	if e != nil {
		return targetPane{}, errors.New("pane-unavailable")
	}
	var rows []targetPane
	if json.Unmarshal(b, &rows) != nil {
		return targetPane{}, errors.New("pane-unavailable")
	}
	for _, p := range rows {
		if p.ID == pane {
			p.RawAgentTool = p.Agent
			p.RawAgentStatus = p.Status
			p.HasRawTarget = true
			if err := validateTargetPane(p, wl); err != nil {
				return p, err
			}
			if p.SessionID == "" {
				p.SessionID = sessionForPane(pane)
			}
			return p, nil
		}
	}
	var prefixMatches []string
	for _, p := range rows {
		if strings.HasPrefix(p.ID, pane) && p.ID != pane {
			prefixMatches = append(prefixMatches, p.ID)
		}
	}
	if len(prefixMatches) == 1 {
		return targetPane{}, &PaneResolutionError{Reason: "pane-id-incomplete", FullPaneID: prefixMatches[0]}
	}
	if len(prefixMatches) > 1 {
		return targetPane{}, &PaneResolutionError{Reason: "ambiguous-pane"}
	}
	// A metadata-only global listing distinguishes a closed pane from one in
	// another Worklane without requesting any other pane's control token.
	c2, cancel2 := context.WithTimeout(ctx, 2*time.Second)
	defer cancel2()
	check := exec.CommandContext(c2, cli, "list", "--json", "panes")
	check.Env = zentty.CommandEnv(socket)
	b2, e2 := check.Output()
	if e2 == nil {
		var all []targetPane
		if json.Unmarshal(b2, &all) == nil {
			for _, x := range all {
				if x.ID == pane {
					return targetPane{}, errors.New("pane-not-in-worklane")
				}
			}
		}
	} else {
		return targetPane{}, errors.New("pane-unavailable")
	}
	return targetPane{}, errors.New("unknown-pane")
}

func readTargetWithHired(ctx context.Context, cli, socket, wl, pane, homeDir string) (targetPane, error) {
	target, err := readTarget(ctx, cli, socket, wl, pane)
	if err != nil && err.Error() == "unknown-pane" && knownPaneRecord(homeDir, pane, wl) {
		return target, errors.New("pane-exited")
	}
	if homeDir == "" || target.ID != pane || target.Worklane != wl || target.Token == "" || (err != nil && err.Error() != "no-agent") {
		return target, err
	}
	callerProc, callerOp := "cli", "read-target"
	if meta := controlLogMetaFromContext(ctx); meta != nil {
		callerProc, callerOp = meta.proc, meta.op
	}
	record, ok := readValidHiredRecordBy(homeDir, cli, socket, pane, wl, callerProc, callerOp)
	if !ok {
		return target, err
	}
	target.AgentPID = record.AgentPID
	target.ResumePending = resumeLaunchReadyWithoutPaneEvent(homeDir, pane, record)
	if target.SessionID == "" {
		target.SessionID = record.SessionID
	}
	target.TranscriptPath = record.TranscriptPath
	target.LastAnswerAt = record.LastAnswerAt
	target.OfficeState = record.OfficeState
	target.OfficeStatus = record.OfficeStatus
	target.OfficePromptAt = record.OfficePromptAt
	target.OfficeInterruptAt = record.OfficeInterruptAt
	target.TranscriptRoot = homeDir
	target.HiredRecord = true
	if target.Agent == "" {
		target.Agent = record.Agent
	}
	if err != nil && strings.TrimSpace(target.Agent) != "" {
		return target, nil
	}
	return target, nil
}

func resumeLaunchReadyWithoutPaneEvent(homeDir, pane string, record hiredPaneRecord) bool {
	// The first successful pane hook writes its session id into hired in the
	// same transaction as the pane row, so an empty session id means no hook
	// has registered this launch yet.
	if homeDir == "" || record.LaunchID == "" || record.SessionID != "" {
		return false
	}
	client, err := hiredStateClient(homeDir)
	if err != nil {
		return false
	}
	status, err := client.GetLaunchStatus(record.LaunchID)
	return err == nil && status.State == "ready" && status.ReadyPaneID == pane && (status.ResumeLatest || status.ResumeSessionID != "")
}

func knownPaneRecord(homeDir, pane, worklaneID string) bool {
	if homeDir == "" || !paneIDRE.MatchString(pane) || !worklaneRE.MatchString(worklaneID) {
		return false
	}
	client, err := hiredStateClient(homeDir)
	if err == nil {
		if stored, getErr := client.GetHired(pane); getErr == nil {
			record := hiredFromState(stored)
			if record.WorklaneID == worklaneID && validHiredRecordFields(pane, record, time.Now().UTC()) {
				return true
			}
		}
	}
	records, err := zentty.ReadPaneRecords(filepath.Join(homeDir, zentty.DirName))
	if err != nil {
		return false
	}
	for _, record := range records {
		if record.PaneID == pane && record.WorklaneID == worklaneID {
			return true
		}
	}
	return false
}

func sessionForPane(pane string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	office := os.Getenv("AGENT_OFFICE_HOME")
	if office == "" {
		office = filepath.Join(home, ".agent-office")
	}
	records, err := zentty.ReadPaneRecords(filepath.Join(office, zentty.DirName))
	if err != nil {
		return ""
	}
	for _, r := range records {
		if r.PaneID == pane {
			return r.SessionID
		}
	}
	return ""
}
func readScreen(ctx context.Context, cli, socket, wl, pane, token string, tail int) (string, error) {
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, cli, "pane", "read", "--pane-id", pane, "--worklane-id", wl, "--pane-token", token, "--scrollback", "--lines", fmt.Sprint(tail))
	cmd.Env = zentty.CommandEnv(socket)
	b, e := cmd.Output()
	if e != nil {
		return "", errors.New("pane-unavailable")
	}
	screen := trimBlankEdges(string(b))
	if strings.TrimSpace(screen) != "" {
		return screen, nil
	}
	current := exec.CommandContext(c, cli, "pane", "read", "--pane-id", pane, "--worklane-id", wl, "--pane-token", token)
	current.Env = zentty.CommandEnv(socket)
	b, e = current.Output()
	if e != nil {
		return "", errors.New("pane-unavailable")
	}
	return trimBlankEdges(string(b)), nil
}
func trimBlankEdges(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}
func runTarget(ctx context.Context, cli, socket string, args ...string) error {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, cli, args...)
	cmd.Env = zentty.CommandEnv(socket)
	if output, err := cmd.CombinedOutput(); err != nil {
		lower := strings.ToLower(string(output))
		result := "pane-unavailable"
		reason := "zentty-command-failed"
		if strings.Contains(lower, "mid-turn") || strings.Contains(lower, "approval") || strings.Contains(lower, "decision") || strings.Contains(lower, "prompt") {
			result = "agent-busy"
			reason = "zentty-refused"
		}
		if meta := controlLogMetaFromContext(ctx); meta != nil {
			entry := controlLogEntry{
				Proc:        meta.proc,
				Op:          meta.op,
				Pane:        meta.pane,
				Worklane:    meta.worklane,
				Agent:       meta.agent,
				StateSource: meta.stateSource,
				Result:      result,
				Reason:      reason,
			}
			if meta.hasTarget {
				applyTargetFields(&entry, meta.target, meta.homeDir != "")
			}
			applyFailedZenttyCommand(&entry, args, output, err, meta.redactToken)
			if meta.hasScreen {
				applyScreenFields(&entry, meta.agent, meta.screen, true, meta.menu, meta.redactToken)
			}
			writeControlLog(meta.homeDir, entry)
		} else if home := resolveControlLogHome(""); home != "" {
			entry := controlLogEntry{
				Proc:   "cli",
				Op:     "zentty-target",
				Result: result,
				Reason: reason,
			}
			applyFailedZenttyCommand(&entry, args, output, err)
			writeControlLog(home, entry)
		}
		return errors.New(result)
	}
	return nil
}
func sendKey(ctx context.Context, cli, socket, wl, pane, token, key string, force bool) error {
	args := []string{"pane", "send-key"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--pane-id", pane, "--worklane-id", wl, "--pane-token", token, key)
	return runTarget(ctx, cli, socket, args...)
}
func sendText(ctx context.Context, cli, socket, wl, pane, token, text string, codex, force bool, baseline string, allowMenuChange bool, homeDirs ...string) error {
	if baseline == "" {
		baseline, _ = readScreen(ctx, cli, socket, wl, pane, token, 80)
	}
	if codex {
		return sendCodexText(ctx, cli, socket, wl, pane, token, text, baseline, allowMenuChange, 1500*time.Millisecond, 5*time.Second, homeDirs...)
	}
	args := []string{"pane", "send"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--pane-id", pane, "--worklane-id", wl, "--pane-token", token, "--", text)
	if err := runTarget(ctx, cli, socket, args...); err != nil {
		return err
	}
	return nil
}

func sendGeminiText(ctx context.Context, cli, socket, wl, pane, token, text string, force bool) error {
	args := []string{"pane", "send", "--paste", "--no-enter"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--pane-id", pane, "--worklane-id", wl, "--pane-token", token, "--", text)
	if err := runTarget(ctx, cli, socket, args...); err != nil {
		return err
	}
	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	return sendKey(ctx, cli, socket, wl, pane, token, "Enter", force)
}

// resetGeminiNeedsInput asks Zentty's Gemini adapter to clear a stale
// needs-input status after a cancelled permission request. It never logs the
// hook payload or reports helper errors to the caller.
func resetGeminiNeedsInput(ctx context.Context, cli, socket, wl, pane string, target targetPane, screen, homeDir string) bool {
	if target.Token == "" {
		return false
	}
	if _, menu := parseGeminiScreenMenu(screen); menu {
		return false
	}
	userHome, _ := os.UserHomeDir()
	sessionID, cwd := transcript.GeminiSessionMetadata(target.TranscriptPath, userHome)
	payload := map[string]string{"hook_event_name": "AfterAgent"}
	if sessionID != "" {
		payload["session_id"] = sessionID
	}
	if cwd != "" {
		payload["cwd"] = cwd
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(callCtx, cli, "gemini-hook", string(raw))
	cmd.Env = append(zentty.CommandEnv(socket),
		"ZENTTY_WORKLANE_ID="+wl,
		"ZENTTY_PANE_ID="+pane,
		"ZENTTY_PANE_TOKEN="+target.Token,
	)
	if err := cmd.Run(); err != nil {
		return false
	}
	waitCtx, waitCancel := context.WithTimeout(ctx, time.Second)
	defer waitCancel()
	for {
		current, err := readTargetWithHired(waitCtx, cli, socket, wl, pane, homeDir)
		if err == nil && current.Status != "needs-input" {
			return true
		}
		if waitCtx.Err() != nil || (err != nil && (err.Error() == "pane-exited" || err.Error() == "unknown-pane")) {
			return false
		}
		sleepWaitBackoff(waitCtx, 100*time.Millisecond)
	}
}

func sendCodexText(ctx context.Context, cli, socket, wl, pane, token, text, baseline string, allowMenuChange bool, pause, startTimeout time.Duration, homeDirs ...string) error {
	args := []string{"pane", "send", "--force", "--no-enter", "--pane-id", pane, "--worklane-id", wl, "--pane-token", token, "--", text}
	if err := runTarget(ctx, cli, socket, args...); err != nil {
		return err
	}
	sleepWaitBackoff(ctx, pause)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := sendKey(ctx, cli, socket, wl, pane, token, "Enter", true); err != nil {
			if paneHasExited(ctx, cli, socket, wl, pane, homeDirs...) {
				return errPaneExitedAfterAnswer
			}
			return err
		}
		started, exited := waitForTurnStartOrExit(ctx, cli, socket, wl, pane, baseline, allowMenuChange, startTimeout, homeDirs...)
		if exited {
			return errPaneExitedAfterAnswer
		}
		if started {
			return nil
		}
	}
	screen, _ := readScreen(ctx, cli, socket, wl, pane, token, 80)
	return &ScreenError{Reason: "agent-not-started", Screen: screen}
}

func paneHasExited(ctx context.Context, cli, socket, wl, pane string, homeDirs ...string) bool {
	p, err := readTargetWithHired(ctx, cli, socket, wl, pane, firstString(homeDirs))
	return (err != nil && (err.Error() == "pane-exited" || err.Error() == "unknown-pane")) || (err == nil && p.Status == "exited")
}

func firstString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func codexComposerNotEmpty(screen string) bool {
	lines := strings.Split(trimBlankEdges(screen), "\n")
	lastWorked := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "Worked for ") {
			lastWorked = i
		}
	}
	composer := -1
	for i := lastWorked + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "› ") || trimmed == "›" {
			composer = i
		}
	}
	if composer < 0 {
		return true // unknown editor state: refuse to append text
	}
	value := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[composer]), "›"))
	if value != "" && !isCodexComposerPlaceholder(value) {
		return true
	}
	for _, line := range lines[composer+1:] {
		continuation := strings.TrimSpace(line)
		if continuation == "" || isCodexComposerFooter(continuation) {
			continue
		}
		return true
	}
	return false
}

func isCodexComposerPlaceholder(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	switch low {
	case "ask codex to do anything", "reply ready", "type a message", "send a message":
		return true
	default:
		return false
	}
}

func isCodexComposerFooter(s string) bool {
	low := strings.ToLower(s)
	return strings.HasPrefix(low, "gpt-") || strings.HasPrefix(s, "← for agents") || strings.HasPrefix(s, "⚠") || strings.HasPrefix(s, "worked for ")
}

func RunWait(ctx context.Context, cli, socket, wl, pane string, tail int, timeout time.Duration, emit func(WaitResult) error, homeDirs ...string) error {
	return runWait(ctx, cli, socket, wl, pane, tail, timeout, emit, firstString(homeDirs), false)
}

// RunWaitWithQuestions opts into Codex's non-blocking question event.
func RunWaitWithQuestions(ctx context.Context, cli, socket, wl, pane string, tail int, timeout time.Duration, emit func(WaitResult) error, homeDir string) error {
	return runWait(ctx, cli, socket, wl, pane, tail, timeout, emit, homeDir, true)
}

func runWait(ctx context.Context, cli, socket, wl, pane string, tail int, timeout time.Duration, emit func(WaitResult) error, homeDir string, includeQuestions bool) (retErr error) {
	var lastTarget targetPane
	waitReason := "wait-error"
	wrappedEmit := func(r WaitResult) error {
		err := emit(r)
		if err == nil {
			waitReason = "wait-event-" + r.Event
		}
		return err
	}
	defer func() {
		entry := controlLogEntry{
			Proc:        "cli",
			Op:          "wait",
			Pane:        pane,
			Worklane:    wl,
			Agent:       normalizeAgent(lastTarget.Agent),
			StateSource: lastTarget.StateSource,
			Reason:      waitReason,
		}
		if retErr == nil {
			entry.Result = "ok"
		} else if errors.Is(retErr, context.DeadlineExceeded) {
			entry.Result = "timeout"
			entry.Reason = "wait-timeout"
			if lastTarget.HasRawTarget {
				applyTargetFields(&entry, lastTarget, homeDir != "")
			}
		} else {
			entry.Result = retErr.Error()
			if lastTarget.HasRawTarget {
				applyTargetFields(&entry, lastTarget, homeDir != "")
			}
		}
		writeControlLog(homeDir, entry)
	}()

	if !validPaneID(pane) {
		waitReason = "wait-invalid-pane"
		return errors.New("invalid-pane")
	}
	if tail < 1 || tail > 500 {
		tail = 40
	}
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	knownAtStart := knownPaneRecord(homeDir, pane, wl)
	if homeDir != "" {
		_ = cleanupHiredRecords(homeDir, cli, socket, "cli", "wait")
		knownAtStart = knownAtStart || knownPaneRecord(homeDir, pane, wl)
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline = withControlLogMeta(deadline, &controlLogMeta{homeDir: homeDir, proc: "cli", op: "wait", pane: pane, worklane: wl})
	noAgentSince := time.Time{}
	codexPaths := make(map[string]string)
	for {
		p, err := readTargetWithHired(deadline, cli, socket, wl, pane, homeDir)
		if p.HasRawTarget {
			lastTarget = p
		}
		if err != nil {
			if err.Error() == "pane-unavailable" {
				if deadline.Err() != nil {
					return err
				}
				sleepWaitBackoff(deadline, 700*time.Millisecond)
				continue
			}
			if deadline.Err() != nil {
				return emitTimeoutForTarget(wrappedEmit, pane, lastTarget, tail, cli, socket, wl)
			}
			if err.Error() == "unknown-pane" && (knownAtStart || lastTarget.HasRawTarget) {
				err = errors.New("pane-exited")
			}
			if err.Error() == "no-agent" && p.ID == pane && p.Agent == "" && p.Token != "" {
				if noAgentSince.IsZero() {
					noAgentSince = time.Now()
				}
				if time.Since(noAgentSince) >= noAgentGracePeriod {
					waitReason = "wait-no-agent"
					return err
				}
				sleepWaitBackoff(deadline, 700*time.Millisecond)
				continue
			}
			if err.Error() == "pane-exited" {
				r := WaitResult{Event: "exited", PaneID: pane, TS: time.Now().UTC().Format(time.RFC3339Nano), LastReply: "", Screen: ""}
				e := wrappedEmit(r)
				if e == ErrWaitContinue {
					waitReason = "wait-pane-exited"
					return errors.New("pane-exited")
				}
				return e
			}
			waitReason = "wait-" + err.Error()
			return err
		}
		noAgentSince = time.Time{}
		if p.Status == "exited" && !p.HiredRecord {
			if e := emitWait(wrappedEmit, deadline, pane, p, "exited", tail, cli, socket, wl); e == ErrWaitContinue {
				waitReason = "wait-pane-exited"
				return errors.New("pane-exited")
			} else {
				return e
			}
		}
		screen, screenErr := readScreen(deadline, cli, socket, wl, pane, p.Token, maxInt(tail, 80))
		if screenErr != nil && screenErr.Error() == "pane-unavailable" {
			if deadline.Err() != nil {
				return screenErr
			}
			sleepWaitBackoff(deadline, 700*time.Millisecond)
			continue
		}
		if screenErr != nil {
			return screenErr
		}
		if p.HiredRecord {
			if normalizeAgent(p.Agent) == "codex" {
				if p.SessionID == "" {
					p.SessionID = sessionForPane(p.ID)
				}
				if cached := codexPaths[p.SessionID]; cached != "" {
					p.CodexTranscriptPath = cached
				}
			}
			state := resolveHiredAgentState(&p, screen)
			if p.CodexTranscriptPath != "" {
				codexPaths[p.SessionID] = p.CodexTranscriptPath
			}
			lastTarget = p
			if includeQuestions && state == "running" {
				if questions := openCodexQuestions(p); len(questions) > 0 {
					e := wrappedEmit(codexQuestionWaitResult(p, questions[0], screen))
					if e == nil {
						return nil
					}
					if e != ErrWaitContinue {
						return e
					}
				}
			}
			if state == "exited" {
				e := emitWait(wrappedEmit, deadline, pane, p, "exited", tail, cli, socket, wl)
				if e == ErrWaitContinue {
					waitReason = "wait-pane-exited"
					return errors.New("pane-exited")
				}
				return e
			}
			if state == "needs-input" {
				e := emitWait(wrappedEmit, deadline, pane, p, "waiting", tail, cli, socket, wl)
				if e == ErrWaitContinue {
					waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
					if deadline.Err() != nil {
						return emitTimeoutForTarget(wrappedEmit, pane, p, tail, cli, socket, wl)
					}
					continue
				}
				return e
			}
			if state == "idle" {
				if normalizeAgent(p.Agent) == "gemini" && p.RawAgentStatus == "needs-input" {
					_ = resetGeminiNeedsInput(deadline, cli, socket, wl, pane, p, screen, homeDir)
				}
				e := emitWait(wrappedEmit, deadline, pane, p, "idle", tail, cli, socket, wl)
				if e == ErrWaitContinue {
					waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
					if deadline.Err() != nil {
						return emitTimeoutForTarget(wrappedEmit, pane, p, tail, cli, socket, wl)
					}
					continue
				}
				return e
			}
			waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
			if deadline.Err() != nil {
				return emitTimeoutForTarget(wrappedEmit, pane, p, tail, cli, socket, wl)
			}
			continue
		}
		if p.Status == "exited" {
			return emitWait(wrappedEmit, deadline, pane, p, "exited", tail, cli, socket, wl)
		}
		if normalizeAgent(p.Agent) == "gemini" {
			state, _, known := geminiTranscriptSnapshot(p.TranscriptPath, screen, time.Now().UTC(), p.LastAnswerAt)
			if !known {
				state = geminiScreenState(screen)
			}
			switch state {
			case geminiExited:
				e := emitWait(wrappedEmit, deadline, pane, p, "exited", tail, cli, socket, wl)
				if e == ErrWaitContinue {
					waitReason = "wait-pane-exited"
					return errors.New("pane-exited")
				}
				return e
			case geminiWaiting:
				e := emitWait(wrappedEmit, deadline, pane, p, "waiting", tail, cli, socket, wl)
				if e == ErrWaitContinue {
					waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
					if deadline.Err() != nil {
						return emitTimeoutForTarget(wrappedEmit, pane, lastTarget, tail, cli, socket, wl)
					}
					continue
				}
				return e
			case geminiIdle:
				if p.Status == "needs-input" {
					_ = resetGeminiNeedsInput(deadline, cli, socket, wl, pane, p, screen, homeDir)
				}
				e := emitWait(wrappedEmit, deadline, pane, p, "idle", tail, cli, socket, wl)
				if e == ErrWaitContinue {
					waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
					if deadline.Err() != nil {
						return emitTimeoutForTarget(wrappedEmit, pane, lastTarget, tail, cli, socket, wl)
					}
					continue
				}
				return e
			default:
				waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
				if deadline.Err() != nil {
					return emitTimeoutForTarget(wrappedEmit, pane, lastTarget, tail, cli, socket, wl)
				}
				continue
			}
		}
		if normalizeAgent(p.Agent) == "claude" {
			resolveClaudeState(&p, screen)
		}
		resolveCodexRunningScreen(&p, screen)
		if p.StateSource == "" {
			p.StateSource = "zentty"
		}
		lastTarget = p
		if includeQuestions && normalizeAgent(p.Agent) == "codex" {
			if questions := openCodexQuestions(p); len(questions) > 0 {
				e := wrappedEmit(codexQuestionWaitResult(p, questions[0], screen))
				if e == nil {
					return nil
				}
				if e != ErrWaitContinue {
					return e
				}
			}
		}
		prompt, hasPrompt := promptForScreen(p.Agent, screen, p.Status == "needs-input")
		if hasPrompt || p.Status == "needs-input" {
			if p.RawAgentStatus == "" && p.StateSource != "transcript" {
				p.StateSource = "screen"
			}
			lastTarget = p
			if e := emitWait(wrappedEmit, deadline, pane, p, "waiting", tail, cli, socket, wl); e == ErrWaitContinue {
				waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
				if deadline.Err() != nil {
					return emitTimeoutForTarget(wrappedEmit, pane, lastTarget, tail, cli, socket, wl)
				}
				continue
			} else {
				return e
			}
		}
		if p.Status == "idle" {
			if e := emitWait(wrappedEmit, deadline, pane, p, "idle", tail, cli, socket, wl); e == ErrWaitContinue {
				waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
				if deadline.Err() != nil {
					return emitTimeoutForTarget(wrappedEmit, pane, lastTarget, tail, cli, socket, wl)
				}
				continue
			} else {
				return e
			}
		}
		if deadline.Err() != nil {
			return emitTimeoutForTarget(wrappedEmit, pane, lastTarget, tail, cli, socket, wl)
		}
		waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
		if deadline.Err() != nil {
			return emitTimeoutForTarget(wrappedEmit, pane, lastTarget, tail, cli, socket, wl)
		}
		_ = prompt
	}
}

func waitForPaneEvents(parent context.Context, cli, socket, wl, pane, token string) {
	started := time.Now()
	c, cancel := context.WithTimeout(parent, 700*time.Millisecond)
	cmd := exec.CommandContext(c, cli, "events", "--json", "--pane-id", pane, "--worklane-id", wl, "--pane-token", token, "--type", "agent.phase", "--type", "attention", "--type", "pane")
	cmd.Env = zentty.CommandEnv(socket)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		sleepWaitBackoff(parent, 700*time.Millisecond)
		return
	}
	if err = cmd.Start(); err != nil {
		cancel()
		sleepWaitBackoff(parent, 700*time.Millisecond)
		return
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	matchedEvent := false
	for scanner.Scan() {
		ev := parseEventRow(scanner.Bytes())
		if ev.Type == "" || eventPaneID(ev) != pane {
			continue
		}
		matchedEvent = true
	}
	_ = cmd.Wait()
	cancel()
	if !matchedEvent {
		sleepWaitBackoff(parent, 700*time.Millisecond-time.Since(started))
	}
}

func openCodexQuestions(p targetPane) []transcript.CodexQuestion {
	if normalizeAgent(p.Agent) != "codex" {
		return nil
	}
	path := p.CodexTranscriptPath
	roots := []string(nil)
	if path == "" {
		path, roots = codexTranscriptPath(p.SessionID)
	} else {
		roots = []string{filepath.Dir(path)}
	}
	if path == "" {
		return nil
	}
	return transcript.ReadOpenCodexQuestions(path, roots)
}

func codexQuestionWaitResult(p targetPane, question transcript.CodexQuestion, screen string) WaitResult {
	blocking := false
	return WaitResult{
		Event:           "question",
		PaneID:          p.ID,
		Agent:           "codex",
		TS:              time.Now().UTC().Format(time.RFC3339Nano),
		QuestionID:      question.QuestionID,
		Title:           question.Title,
		QuestionOptions: codexQuestionDisplayOptions(question),
		Blocking:        &blocking,
		TurnRunning:     true,
		LastReply:       lastReply(p, screen),
		Screen:          screen,
	}
}

func codexQuestionDisplayOptions(question transcript.CodexQuestion) []string {
	options := append([]string(nil), question.Options...)
	options = append(options, "Other")
	return options
}

func sleepWaitBackoff(ctx context.Context, duration time.Duration) {
	if duration <= 0 {
		return
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func emitTimeoutForTarget(emit func(WaitResult) error, pane string, p targetPane, tail int, cli, socket, wl string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	screen := ""
	if p.Token != "" {
		screen, _ = readScreen(ctx, cli, socket, wl, pane, p.Token, tail)
	}
	_ = emit(WaitResult{Event: "timeout", PaneID: pane, Agent: normalizeAgent(p.Agent), TS: time.Now().UTC().Format(time.RFC3339Nano), Screen: screen, LastReply: lastReply(p, screen)})
	return context.DeadlineExceeded
}
func emitWait(emit func(WaitResult) error, ctx context.Context, pane string, p targetPane, event string, tail int, cli, socket, wl string) error {
	screen, _ := readScreen(ctx, cli, socket, wl, pane, p.Token, tail)
	fullScreen := screen
	if full, err := readScreen(ctx, cli, socket, wl, pane, p.Token, maxInt(tail, 80)); err == nil {
		fullScreen = full
	}
	res := WaitResult{Event: event, PaneID: pane, Agent: normalizeAgent(p.Agent), TS: time.Now().UTC().Format(time.RFC3339Nano), LastReply: lastReply(p, fullScreen), Screen: screen}
	if p.StateSource == "" {
		p.StateSource = "zentty"
	}
	if event == "waiting" {
		prompt, ok := screenPrompt{}, false
		if normalizeAgent(p.Agent) == "gemini" {
			prompt, ok = resolveGeminiAskUserPrompt(p.TranscriptPath, fullScreen)
		} else {
			prompt, ok = promptForScreen(p.Agent, fullScreen, true)
		}
		if ok {
			res.Question = prompt.Question
			res.Command = prompt.Command
			res.Options = prompt.Options
			res.PromptID = promptID(prompt)
		} else {
			res.Question = screen
			res.Options = []WaitOption{}
			res.PromptID = promptID(screenPrompt{Question: res.Question})
		}
	}
	return emit(res)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func lastCodexReply(screen string) string {
	lines := strings.Split(trimBlankEdges(screen), "\n")
	user := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "› ") && trimmed != "› Ask Codex to do anything" {
			user = i
		}
	}
	if user < 0 {
		return ""
	}
	start := -1
	for i := user + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "• ") {
			start = i
		}
	}
	if start < 0 {
		return ""
	}
	end := -1
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "Worked for ") {
			end = i
			break
		}
	}
	if end < 0 {
		return ""
	}
	var reply []string
	for i := start; i < end; i++ {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "└ Tip:") {
			continue
		}
		if i == start {
			line = strings.TrimSpace(strings.TrimPrefix(line, "• "))
		}
		reply = append(reply, line)
	}
	return strings.TrimSpace(strings.Join(reply, "\n"))
}

func lastReply(p targetPane, screen string) string {
	switch normalizeAgent(p.Agent) {
	case "claude":
		if path, roots := claudeTranscriptPath(p); path != "" {
			return transcript.ReadClaudeLastReply(path, roots)
		}
		return ""
	case "gemini":
		_, reply, _ := geminiTranscriptSnapshot(p.TranscriptPath, screen, time.Now().UTC(), p.LastAnswerAt)
		return reply
	case "agy", "antigravity":
		home, err := os.UserHomeDir()
		if err == nil {
			sessionID := p.SessionID
			if sessionID == "" {
				sessionID = sessionForPane(p.ID)
			}
			if path := agyTranscriptPath(sessionID, home); path != "" {
				return transcript.LastAgyReply(path, home)
			}
		}
		return ""
	case "codex":
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		path := p.CodexTranscriptPath
		if path == "" {
			sessionID := p.SessionID
			if sessionID == "" {
				sessionID = sessionForPane(p.ID)
			}
			path, _ = codexTranscriptPath(sessionID)
		}
		if path == "" {
			return ""
		}
		return transcriptRead(path, home, "codex")
	}
	if _, waiting := parseScreen(p.Agent, screen); waiting {
		return ""
	}
	lines := strings.Split(trimBlankEdges(screen), "\n")
	if len(lines) > 0 {
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			low := strings.ToLower(line)
			if line == "" || strings.HasPrefix(line, "─") || strings.HasPrefix(low, "haiku ") || strings.HasPrefix(low, "gpt-") || strings.Contains(low, "auto mode on") || strings.Contains(low, "to navigate") || strings.HasPrefix(line, "❯") {
				continue
			}
			return line
		}
	}
	return ""
}

func waitForTurnStart(parent context.Context, cli, socket, wl, pane, baseline string, allowMenuChange bool, timeout time.Duration, homeDirs ...string) bool {
	started, _ := waitForTurnStartOrExit(parent, cli, socket, wl, pane, baseline, allowMenuChange, timeout, homeDirs...)
	return started
}

func waitForTurnStartOrExit(parent context.Context, cli, socket, wl, pane, baseline string, allowMenuChange bool, timeout time.Duration, homeDirs ...string) (bool, bool) {
	deadline, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	homeDir := firstString(homeDirs)
	for deadline.Err() == nil {
		p, err := readTargetWithHired(deadline, cli, socket, wl, pane, homeDir)
		if err != nil && (err.Error() == "pane-exited" || err.Error() == "unknown-pane") {
			return false, true
		}
		if err == nil {
			if p.Status == "exited" {
				return false, true
			}
			if p.Status == "running" {
				return true, false
			}
			if allowMenuChange {
				if screen, e := readScreen(deadline, cli, socket, wl, pane, p.Token, 80); e == nil {
					before, wasMenu := parseScreen(p.Agent, baseline)
					after, isMenu := parseScreen(p.Agent, screen)
					if wasMenu && (!isMenu || promptID(before) != promptID(after)) {
						return true, false
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false, false
}

func waitGeminiMenuChange(parent context.Context, cli, socket, wl, pane, expectedPromptID string, timeout time.Duration, homeDirs ...string) (bool, bool) {
	deadline, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	homeDir := firstString(homeDirs)
	for deadline.Err() == nil {
		p, err := readTargetWithHired(deadline, cli, socket, wl, pane, homeDir)
		if err != nil && (err.Error() == "pane-exited" || err.Error() == "unknown-pane") {
			return false, true
		}
		if err == nil {
			if p.Status == "exited" {
				return false, true
			}
			screen, screenErr := readScreen(deadline, cli, socket, wl, pane, p.Token, 80)
			if screenErr == nil {
				prompt, isMenu := resolveGeminiAskUserPrompt(p.TranscriptPath, screen)
				if !isMenu || promptID(prompt) != expectedPromptID {
					return true, false
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false, false
}

func transcriptRead(path, home, agent string) string { // bounded and root-confined; parse helper owns JSONL semantics.
	client := normalizeAgent(agent)
	if client == "claude" {
		client = "claude"
	}
	if client != "codex" && client != "claude" {
		return ""
	}
	entries := transcript.ReadTailFor(path, []string{home}, client, 1)
	if len(entries) == 0 {
		return ""
	}
	return entries[len(entries)-1].Text
}

func RunAnswer(ctx context.Context, cli, socket, wl, pane, agent string, promptExpected string, number int, text string, hasNumber, hasPrompt bool, homeDirs ...string) (answerResult, error) {
	return runAnswer(ctx, cli, socket, wl, pane, agent, promptExpected, number, text, hasNumber, hasPrompt, false, homeDirs...)
}

// RunAnswerQuestion answers one active Codex request_user_input_async item.
func RunAnswerQuestion(ctx context.Context, cli, socket, wl, pane, questionID string, number int, text, homeDir string) (answerResult, error) {
	meta := &controlLogMeta{homeDir: homeDir, proc: "cli", op: "answer", pane: pane, worklane: wl, agent: "codex"}
	result, reason, err := runAnswerQuestion(ctx, cli, socket, wl, pane, questionID, number, text, homeDir, meta)
	logAnswerOutcome(meta, reason, err)
	return result, err
}

func runAnswerQuestion(ctx context.Context, cli, socket, wl, pane, questionID string, number int, text, homeDir string, meta *controlLogMeta) (answerResult, string, error) {
	if !validPaneID(pane) || strings.TrimSpace(questionID) == "" {
		return answerResult{}, "question-invalid", errors.New("invalid-arguments")
	}
	p, err := readTargetWithHired(ctx, cli, socket, wl, pane, homeDir)
	if err != nil {
		return answerResult{}, "question-read-target-" + err.Error(), err
	}
	meta.agent, meta.target, meta.hasTarget = normalizeAgent(p.Agent), p, true
	if meta.agent != "codex" {
		return answerResult{}, "question-closed", errors.New("question-closed")
	}
	questions := openCodexQuestions(p)
	var question *transcript.CodexQuestion
	questionIndex := -1
	for i := range questions {
		if questions[i].QuestionID == questionID {
			question = &questions[i]
			questionIndex = i
			break
		}
	}
	if question == nil {
		return answerResult{}, "question-closed", errors.New("question-closed")
	}
	other := len(question.Options) + 1
	if number < 1 || number > other {
		return answerResult{}, "question-bad-option", errors.New("bad-option")
	}
	if number == other && strings.TrimSpace(text) == "" {
		return answerResult{}, "question-empty-text", errors.New("empty-text")
	}
	if number != other && text != "" {
		return answerResult{}, "question-option-takes-no-text", errors.New("option-takes-no-text")
	}
	ctx = withControlLogMeta(ctx, meta)
	pickerOpen := false
	fail := func(reason string, cause error) (answerResult, string, error) {
		if pickerOpen && !restoreCodexQuestionComposer(ctx, cli, socket, wl, pane, p.Token, len(questions)) {
			return answerResult{}, "question-picker-stuck", errors.New("question-picker-stuck")
		}
		return answerResult{}, reason, cause
	}
	screen, err := readScreen(ctx, cli, socket, wl, pane, p.Token, 120)
	if err != nil {
		return answerResult{}, "question-read-screen-failed", err
	}
	meta.screen, meta.hasScreen = screen, true
	picker, pickerOpen := parseCodexQuestionPicker(screen)
	if !pickerOpen {
		if !codexQuestionQueueVisible(screen) {
			return answerResult{}, "question-not-opened", errors.New("question-not-opened")
		}
		pickerOpen = true // The key may be accepted even if the terminal read lags or fails.
		if err := sendKey(ctx, cli, socket, wl, pane, p.Token, "S-Left", true); err != nil {
			return fail("question-open-failed", err)
		}
		var opened bool
		screen, picker, opened = waitForCodexQuestionPicker(ctx, cli, socket, wl, pane, p.Token, nil, 2*time.Second)
		if !opened {
			meta.screen = screen
			return fail("question-not-opened", errors.New("question-not-opened"))
		}
		pickerOpen = true
	}
	meta.screen = screen
	for steps := 0; !codexQuestionPickerMatches(picker, questions, questionIndex, question); steps++ {
		if steps >= len(questions) {
			return fail("question-not-opened", errors.New("question-not-opened"))
		}
		if picker.Position < 1 || picker.Total != len(questions) {
			return fail("question-position-unknown", errors.New("question-position-unknown"))
		}
		previous := picker
		direction := "S-Left"
		if questionIndex < picker.Position-1 {
			direction = "S-Right"
		}
		if err := sendKey(ctx, cli, socket, wl, pane, p.Token, direction, true); err != nil {
			return fail("question-navigation-failed", err)
		}
		screen, picker, pickerOpen = waitForCodexQuestionPicker(ctx, cli, socket, wl, pane, p.Token, &previous, 2*time.Second)
		meta.screen = screen
		if !pickerOpen {
			pickerOpen = true // A picker was open before navigation; verify recovery even if it disappeared.
			return fail("question-navigation-failed", errors.New("question-navigation-failed"))
		}
	}
	if picker.Selected != 1 {
		return fail("question-picker-invalid", errors.New("question-picker-invalid"))
	}
	for i := 1; i < number; i++ {
		if err := sendKey(ctx, cli, socket, wl, pane, p.Token, "Down", true); err != nil {
			return fail("question-select-failed", err)
		}
	}
	if err := sendKey(ctx, cli, socket, wl, pane, p.Token, "Enter", true); err != nil {
		return fail("question-submit-failed", err)
	}
	if number == other {
		if err := runTarget(ctx, cli, socket, "pane", "send", "--paste", "--no-enter", "--force", "--pane-id", pane, "--worklane-id", wl, "--pane-token", p.Token, "--", text); err != nil {
			return fail("question-text-failed", err)
		}
		if err := sendKey(ctx, cli, socket, wl, pane, p.Token, "Enter", true); err != nil {
			return fail("question-text-submit-failed", err)
		}
	}
	pickerOpen = false
	path := p.CodexTranscriptPath
	if path == "" {
		path, _ = codexTranscriptPath(p.SessionID)
	}
	if path == "" || !waitForCodexQuestionReply(ctx, path, []string{filepath.Dir(path)}, questionID, 5*time.Second) {
		return answerResult{}, "question-not-answered", errors.New("question-not-answered")
	}
	return answerResult{Status: "answered", PaneID: pane, QuestionID: questionID}, "question-answered", nil
}

func codexQuestionQueueVisible(screen string) bool {
	start := strings.LastIndex(screen, "Queued follow-up inputs")
	if start < 0 {
		return false
	}
	section := screen[start:]
	return strings.Contains(section, "⇧← to answer") && strings.Contains(section, "? ")
}

type codexQuestionPicker struct {
	Title    string
	Options  []string
	Selected int
	Position int
	Total    int
}

var codexQuestionOptionRE = regexp.MustCompile(`^\s*(›\s*)?([0-9]+)\.\s*(.*?)\s*$`)
var codexQuestionProgressRE = regexp.MustCompile(`^([0-9]+)\s+of\s+([0-9]+)$`)

func parseCodexQuestionPicker(screen string) (codexQuestionPicker, bool) {
	start := strings.LastIndex(screen, "Queued follow-up inputs")
	footer := strings.LastIndex(screen, "enter submit")
	if start < 0 || footer <= start {
		return codexQuestionPicker{}, false
	}
	lines := strings.Split(screen[start+len("Queued follow-up inputs"):footer], "\n")
	var parsed codexQuestionPicker
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "? ") {
			continue
		}
		if progress := codexQuestionProgressRE.FindStringSubmatch(trimmed); progress != nil {
			parsed.Position, _ = strconv.Atoi(progress[1])
			parsed.Total, _ = strconv.Atoi(progress[2])
			continue
		}
		match := codexQuestionOptionRE.FindStringSubmatch(line)
		if match != nil {
			label := strings.TrimSpace(match[3])
			if label == "" {
				return codexQuestionPicker{}, false
			}
			parsed.Options = append(parsed.Options, label)
			if match[1] != "" {
				selected, _ := strconv.Atoi(match[2])
				parsed.Selected = selected
			}
			continue
		}
		if parsed.Title == "" {
			parsed.Title = trimmed
		}
	}
	return parsed, parsed.Title != "" && len(parsed.Options) > 0 && parsed.Selected > 0
}

func codexQuestionPickerMatches(picker codexQuestionPicker, questions []transcript.CodexQuestion, targetIndex int, target *transcript.CodexQuestion) bool {
	if target == nil || picker.Title != target.Title || len(picker.Options) != len(target.Options)+1 {
		return false
	}
	if picker.Position > 0 && picker.Total == len(questions) {
		return picker.Position-1 == targetIndex
	}
	matches := 0
	for _, question := range questions {
		if picker.Title == question.Title && len(picker.Options) == len(question.Options)+1 {
			matches++
		}
	}
	return matches == 1
}

func waitForCodexQuestionPicker(ctx context.Context, cli, socket, wl, pane, token string, previous *codexQuestionPicker, timeout time.Duration) (string, codexQuestionPicker, bool) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var screen string
	for {
		current, err := readScreen(ctx, cli, socket, wl, pane, token, 120)
		if err == nil {
			screen = current
			picker, ok := parseCodexQuestionPicker(current)
			if ok && (previous == nil || !sameCodexQuestionPicker(picker, *previous)) {
				return current, picker, true
			}
			if previous != nil && !ok {
				return current, codexQuestionPicker{}, false
			}
		}
		select {
		case <-ctx.Done():
			return screen, codexQuestionPicker{}, false
		case <-deadline.C:
			return screen, codexQuestionPicker{}, false
		case <-ticker.C:
		}
	}
}

func sameCodexQuestionPicker(a, b codexQuestionPicker) bool {
	if a.Title != b.Title || a.Selected != b.Selected || a.Position != b.Position || a.Total != b.Total || len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		if a.Options[i] != b.Options[i] {
			return false
		}
	}
	return true
}

func restoreCodexQuestionComposer(ctx context.Context, cli, socket, wl, pane, token string, maxSteps int) bool {
	for step := 0; step <= maxSteps; step++ {
		screen, err := readScreen(ctx, cli, socket, wl, pane, token, 120)
		if err != nil {
			return false
		}
		picker, open := parseCodexQuestionPicker(screen)
		if !open && codexQuestionComposerVisible(screen) {
			return true
		}
		if !open && !codexQuestionMainPromptVisible(screen) {
			return false
		}
		if err := sendKey(ctx, cli, socket, wl, pane, token, "S-Right", true); err != nil {
			return false
		}
		var previous *codexQuestionPicker
		if open {
			previous = &picker
		}
		nextScreen, changed := waitForCodexQuestionBackState(ctx, cli, socket, wl, pane, token, previous, 2*time.Second)
		if !changed {
			return false
		}
		if codexQuestionComposerVisible(nextScreen) {
			return true
		}
		if _, stillOpen := parseCodexQuestionPicker(nextScreen); !stillOpen && !codexQuestionMainPromptVisible(nextScreen) {
			return false
		}
	}
	return false
}

func waitForCodexQuestionBackState(ctx context.Context, cli, socket, wl, pane, token string, previous *codexQuestionPicker, timeout time.Duration) (string, bool) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var screen string
	for {
		current, err := readScreen(ctx, cli, socket, wl, pane, token, 120)
		if err == nil {
			screen = current
			picker, open := parseCodexQuestionPicker(current)
			if codexQuestionComposerVisible(current) || (!open && codexQuestionMainPromptVisible(current)) {
				return current, true
			}
			if previous != nil && !open {
				return current, true
			}
			if open && (previous == nil || !sameCodexQuestionPicker(picker, *previous)) {
				return current, true
			}
		}
		select {
		case <-ctx.Done():
			return screen, false
		case <-deadline.C:
			return screen, false
		case <-ticker.C:
		}
	}
}

func codexQuestionComposerVisible(screen string) bool {
	for _, line := range strings.Split(screen, "\n") {
		if strings.TrimSpace(line) == "› Ask Codex to do anything" {
			return true
		}
	}
	return false
}

func codexQuestionMainPromptVisible(screen string) bool {
	return strings.Contains(strings.ToLower(screen), "main prompt")
}

func waitForCodexQuestionReply(ctx context.Context, path string, roots []string, questionID string, timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if transcript.CodexQuestionAnswered(path, roots, questionID) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
		}
	}
}

func RunAnswerInterrupt(ctx context.Context, cli, socket, wl, pane, text string, timeout time.Duration, homeDir string) (answerResult, error) {
	result, err := runInterrupt(ctx, cli, socket, wl, pane, timeout, homeDir)
	if err != nil {
		return answerResult{}, err
	}
	return runAnswer(ctx, cli, socket, wl, pane, "", "", 0, text, false, false, result.Status == "interrupted", homeDir)
}

func runAnswer(ctx context.Context, cli, socket, wl, pane, agent string, promptExpected string, number int, text string, hasNumber, hasPrompt, afterInterrupt bool, homeDirs ...string) (answerResult, error) {
	homeDir := firstString(homeDirs)
	res, meta, reason, err := runAnswerWithMeta(ctx, cli, socket, wl, pane, agent, promptExpected, number, text, hasNumber, hasPrompt, "answer", homeDir, afterInterrupt)
	logAnswerOutcome(meta, reason, err)
	return res, err
}

func logAnswerOutcome(meta *controlLogMeta, reason string, err error) {
	if meta == nil {
		return
	}
	if err == nil {
		writeControlLog(meta.homeDir, controlLogEntry{
			Proc:        meta.proc,
			Op:          meta.op,
			Pane:        meta.pane,
			Worklane:    meta.worklane,
			Agent:       meta.agent,
			StateSource: meta.stateSource,
			Result:      "ok",
			Reason:      reason,
		})
		return
	}
	entry := controlLogEntry{
		Proc:        meta.proc,
		Op:          meta.op,
		Pane:        meta.pane,
		Worklane:    meta.worklane,
		Agent:       meta.agent,
		StateSource: meta.stateSource,
		Result:      err.Error(),
		Reason:      reason,
	}
	if meta.hasTarget {
		applyTargetFields(&entry, meta.target, meta.homeDir != "")
	}
	if meta.hasScreen {
		applyScreenFields(&entry, meta.agent, meta.screen, true, meta.menu, meta.redactToken)
	}
	writeControlLog(meta.homeDir, entry)
}

func runAnswerWithMeta(ctx context.Context, cli, socket, wl, pane, agent string, promptExpected string, number int, text string, hasNumber, hasPrompt bool, op, homeDir string, afterInterrupt ...bool) (answerResult, *controlLogMeta, string, error) {
	proc := "cli"
	if parent := controlLogMetaFromContext(ctx); parent != nil {
		proc = parent.proc
		if parent.proc == "server" {
			op = parent.op
		}
	}
	meta := &controlLogMeta{
		homeDir:  homeDir,
		proc:     proc,
		op:       op,
		pane:     pane,
		worklane: wl,
		agent:    normalizeAgent(agent),
	}
	ctx = withControlLogMeta(ctx, meta)
	acceptTranscriptIdle := len(afterInterrupt) > 0 && afterInterrupt[0]
	if !validPaneID(pane) {
		return answerResult{}, meta, "invalid-pane", errors.New("invalid-pane")
	}
	if homeDir != "" {
		_ = cleanupHiredRecords(homeDir, cli, socket, proc, op)
	}
	p, err := readTargetWithHired(ctx, cli, socket, wl, pane, homeDir)
	if p.HasRawTarget {
		meta.hasTarget = true
		meta.target = p
		meta.redactToken = p.Token
	}
	if err != nil {
		if err.Error() == "no-agent" && homeDir != "" && !knownPaneRecord(homeDir, pane, wl) {
			return answerResult{}, meta, "unknown-pane", errors.New("unknown-pane")
		}
		return answerResult{}, meta, "read-target-" + err.Error(), err
	}
	if homeDir != "" && !knownPaneRecord(homeDir, pane, wl) {
		return answerResult{}, meta, "unknown-pane", errors.New("unknown-pane")
	}
	if agent == "" {
		agent = normalizeAgent(p.Agent)
	} else {
		agent = normalizeAgent(agent)
	}
	meta.agent = agent
	if os.Getenv("ZENTTY_PANE_ID") == pane {
		return answerResult{}, meta, "own-pane", errors.New("own-pane")
	}
	if os.Getenv("AGENT_OFFICE_HIRED") == "1" && proc != "server" {
		return answerResult{}, meta, "hired-cannot-answer", errors.New("hired-cannot-answer")
	}
	readLines := 80
	if strings.EqualFold(agent, "codex") {
		readLines = 160 // Async question pickers render below the active-turn transcript.
	}
	screen, err := readScreen(ctx, cli, socket, wl, pane, p.Token, readLines)
	if err != nil {
		return answerResult{}, meta, "read-screen-failed", err
	}
	meta.hasScreen = true
	meta.screen = screen
	if strings.EqualFold(agent, "codex") {
		if _, open := parseCodexQuestionPicker(screen); open {
			meta.menu = true
			return answerResult{}, meta, "codex-question-picker-open", errors.New("question-picker-open: use answer --question <questionId> <n>")
		}
	}
	if p.HiredRecord {
		resolveHiredAgentState(&p, screen)
		meta.stateSource = p.StateSource
		meta.target = p
	}
	resolveCodexRunningScreen(&p, screen)
	if normalizeAgent(agent) == "codex" && p.StateSource == "screen" {
		meta.stateSource = p.StateSource
		meta.target = p
	}
	var prompt screenPrompt
	var menu bool
	geminiNeedsInput := false
	if strings.EqualFold(agent, "gemini") {
		state := geminiTurnState("")
		known := false
		if p.HiredRecord {
			known = true
			switch p.Status {
			case "idle":
				state = geminiIdle
			case "needs-input":
				state = geminiWaiting
			case "exited":
				state = geminiExited
			default:
				state = geminiBusy
			}
		} else {
			state, _, known = geminiTranscriptSnapshot(p.TranscriptPath, screen, time.Now().UTC(), p.LastAnswerAt)
		}
		if !known {
			state = geminiScreenState(screen)
		}
		switch state {
		case geminiExited:
			return answerResult{}, meta, "gemini-screen-exited", errors.New("pane-exited")
		case geminiBusy:
			return answerResult{}, meta, "gemini-busy", errors.New("agent-busy")
		case geminiComposer:
			if text != "" && !hasNumber {
				return answerResult{}, meta, "gemini-composer-not-empty", errors.New("composer-not-empty")
			}
			return answerResult{}, meta, "gemini-composer", errors.New("agent-busy")
		case geminiWaiting:
			prompt, menu = resolveGeminiAskUserPrompt(p.TranscriptPath, screen)
			meta.menu = menu
			if !menu {
				return answerResult{}, meta, "gemini-waiting-no-menu", errors.New("agent-busy")
			}
		case geminiIdle:
			geminiNeedsInput = p.RawAgentStatus == "needs-input"
			p.Status = "idle"
			prompt, menu = screenPrompt{}, false
			meta.menu = false
		default:
			return answerResult{}, meta, "gemini-state-unknown", errors.New("agent-busy")
		}
	} else {
		if strings.EqualFold(agent, "claude") && !p.HiredRecord {
			resolveClaudeState(&p, screen)
			meta.stateSource = p.StateSource
			meta.target = p
		}
		prompt, menu = promptForScreen(agent, screen, p.Status == "needs-input")
		meta.menu = menu
	}
	if strings.EqualFold(agent, "codex") && !menu && codexComposerNotEmpty(screen) {
		return answerResult{}, meta, "codex-composer-not-empty", errors.New("composer-not-empty")
	}
	if normalizeAgent(agent) == "codex" && control.ParseCodexScreen(screen).Kind == control.CodexScreenSessionLocked && !hasNumber {
		return answerResult{}, meta, "session-open-elsewhere", errors.New("session-open-elsewhere")
	}
	pid := ""
	if menu {
		pid = promptID(prompt)
	}
	if hasPrompt && (!menu || pid != promptExpected) {
		return answerResult{}, meta, "prompt-changed", errors.New("prompt-changed")
	}
	if menu && normalizeAgent(agent) == "gemini" && len(prompt.Options) == 0 && hasNumber {
		return answerResult{}, meta, "prompt-changed", errors.New("prompt-changed")
	}
	if menu && !hasNumber && strings.EqualFold(agent, "gemini") && strings.TrimSpace(text) != "" && len(prompt.Options) > 0 && prompt.Options[len(prompt.Options)-1].Text {
		hasNumber = true
		number = prompt.Options[len(prompt.Options)-1].N
	}
	if menu && !hasNumber {
		return answerResult{}, meta, "prompt-needs-option", errors.New("prompt-needs-option")
	}
	if !menu && hasNumber {
		return answerResult{}, meta, "no-menu-for-option", errors.New("prompt-changed")
	}
	if !menu && p.Status != "idle" {
		if acceptTranscriptIdle && p.Status != "exited" {
			p.Status = "idle"
		}
	}
	if !menu && p.Status != "idle" {
		return answerResult{}, meta, "status-not-idle", errors.New("agent-busy")
	}
	if !menu {
		if strings.TrimSpace(text) == "" {
			return answerResult{}, meta, "empty-text", errors.New("empty-text")
		}
		codex := strings.EqualFold(agent, "codex")
		previousLastAnswerAt := p.LastAnswerAt
		force := p.RawAgentStatus == "" && (p.HiredRecord || strings.EqualFold(agent, "claude") && p.StateSource == "transcript" && p.Status == "idle")
		if p.HiredRecord && p.StateSource == "transcript" && p.Status == "idle" && p.RawAgentStatus != "" && p.RawAgentStatus != "idle" {
			force = true
		}
		if p.HiredRecord && (strings.EqualFold(agent, "claude") || strings.EqualFold(agent, "codex") || strings.EqualFold(agent, "gemini") || normalizeAgent(agent) == "agy") {
			at := time.Now().UTC()
			if !setHiredPaneLastAnswer(homeDir, cli, socket, pane, wl, p.AgentPID, at, proc, op) {
				return answerResult{}, meta, "answer-state-unavailable", errors.New("answer-state-unavailable")
			}
			p.LastAnswerAt = at.UTC()
		}
		if geminiNeedsInput {
			force = !resetGeminiNeedsInput(ctx, cli, socket, wl, pane, p, screen, homeDir)
		}
		var sendErr error
		if normalizeAgent(agent) == "gemini" {
			sendErr = sendGeminiText(ctx, cli, socket, wl, pane, p.Token, text, force)
		} else {
			sendErr = sendText(ctx, cli, socket, wl, pane, p.Token, text, codex, force, screen, false, homeDir)
		}
		if sendErr != nil {
			err = sendErr
			if (err.Error() == "agent-busy" || err.Error() == "pane-unavailable" && !codex) && p.HiredRecord && (strings.EqualFold(agent, "claude") || strings.EqualFold(agent, "codex") || strings.EqualFold(agent, "gemini") || normalizeAgent(agent) == "agy") {
				if !setHiredPaneLastAnswer(homeDir, cli, socket, pane, wl, p.AgentPID, previousLastAnswerAt, proc, op) {
					return answerResult{}, meta, "answer-state-unavailable", errors.New("answer-state-unavailable")
				}
			}
			if errors.Is(err, errPaneExitedAfterAnswer) || paneHasExited(ctx, cli, socket, wl, pane, homeDir) {
				return answerResult{Status: "answered", PaneID: pane, Exited: true}, meta, "answered-exited", nil
			}
			if err.Error() == "agent-busy" {
				return answerResult{}, meta, "send-text-busy", err
			}
			return answerResult{}, meta, "send-text-failed", err
		}
		if !codex && !waitForTurnStart(ctx, cli, socket, wl, pane, screen, false, 5*time.Second, homeDir) {
			if paneHasExited(ctx, cli, socket, wl, pane, homeDir) {
				return answerResult{Status: "answered", PaneID: pane, Exited: true}, meta, "answered-exited", nil
			}
			return answerResult{}, meta, "agent-not-started", errors.New("agent-not-started")
		}
		return answerResult{Status: "answered", PaneID: pane}, meta, "answered", nil
	}
	idx := -1
	for i, o := range prompt.Options {
		if o.N == number {
			idx = i
			if text != "" && !o.Text {
				return answerResult{}, meta, "option-takes-no-text", errors.New("option-takes-no-text")
			}
			break
		}
	}
	if idx < 0 {
		return answerResult{}, meta, "bad-option", errors.New("bad-option")
	}
	if normalizeAgent(agent) == "codex" && control.ParseCodexScreen(screen).Kind == control.CodexScreenSessionLocked {
		key := prompt.Options[idx].Key
		if key == "" {
			return answerResult{}, meta, "menu-screen-unknown", errors.New("screen-unknown")
		}
		if err := sendKey(ctx, cli, socket, wl, pane, p.Token, key, true); err != nil {
			return answerResult{}, meta, "menu-send-key-failed", err
		}
		if !waitForCodexLockToChange(ctx, cli, socket, wl, pane, p.Token, codexPromptAnswerTimeout) {
			return answerResult{}, meta, "prompt-not-answered", errPromptNotAnswered
		}
		return answerResult{Status: "answered", PaneID: pane, PromptID: pid}, meta, "answered", nil
	}
	for steps := 0; steps <= len(prompt.Options); steps++ {
		fresh, readErr := readScreen(ctx, cli, socket, wl, pane, p.Token, 80)
		if readErr != nil {
			return answerResult{}, meta, "menu-read-screen-failed", readErr
		}
		current, ok := screenPrompt{}, false
		if normalizeAgent(agent) == "gemini" {
			current, ok = resolveGeminiAskUserPrompt(p.TranscriptPath, fresh)
		} else {
			current, ok = promptForScreen(agent, fresh, true)
		}
		meta.screen = fresh
		meta.menu = ok
		if !ok || promptID(current) != pid {
			return answerResult{}, meta, "menu-prompt-changed", errors.New("prompt-changed")
		}
		if current.Selected < 0 {
			return answerResult{}, meta, "menu-screen-unknown", errors.New("screen-unknown")
		}
		if current.Selected == idx {
			break
		}
		key := "Down"
		if current.Selected > idx {
			key = "Up"
		}
		if err = sendKey(ctx, cli, socket, wl, pane, p.Token, key, true); err != nil {
			if err.Error() == "agent-busy" {
				return answerResult{}, meta, "menu-send-key-busy", err
			}
			return answerResult{}, meta, "menu-send-key-failed", err
		}
		time.Sleep(100 * time.Millisecond)
		if steps == len(prompt.Options) {
			return answerResult{}, meta, "menu-screen-unknown", errors.New("screen-unknown")
		}
	}
	fresh, readErr := readScreen(ctx, cli, socket, wl, pane, p.Token, 80)
	if readErr != nil {
		return answerResult{}, meta, "menu-read-screen-failed", readErr
	}
	current, ok := screenPrompt{}, false
	if normalizeAgent(agent) == "gemini" {
		current, ok = resolveGeminiAskUserPrompt(p.TranscriptPath, fresh)
	} else {
		current, ok = promptForScreen(agent, fresh, true)
	}
	meta.screen = fresh
	meta.menu = ok
	if !ok || promptID(current) != pid || current.Selected != idx {
		return answerResult{}, meta, "menu-prompt-changed", errors.New("prompt-changed")
	}
	if err = sendKey(ctx, cli, socket, wl, pane, p.Token, "Enter", true); err != nil {
		if err.Error() == "agent-busy" {
			return answerResult{}, meta, "menu-send-key-busy", err
		}
		return answerResult{}, meta, "menu-send-key-failed", err
	}
	if strings.EqualFold(agent, "claude") && !waitForPromptToDisappear(ctx, cli, socket, wl, pane, p.Token, agent, pid, 5*time.Second) {
		return answerResult{}, meta, "prompt-not-answered", errPromptNotAnswered
	}
	if normalizeAgent(agent) == "codex" {
		if err := confirmCodexMenuAnswer(ctx, cli, socket, wl, pane, p.Token, pid, idx, codexPromptAnswerTimeout); err != nil {
			if errors.Is(err, errPromptNotAnswered) {
				return answerResult{}, meta, "prompt-not-answered", errPromptNotAnswered
			}
			if err.Error() == "agent-busy" {
				return answerResult{}, meta, "menu-send-key-busy", err
			}
			return answerResult{}, meta, "menu-send-key-failed", err
		}
	}
	if normalizeAgent(agent) == "gemini" && prompt.Options[idx].Text && text != "" {
		if err = sendText(ctx, cli, socket, wl, pane, p.Token, text, false, true, "", false, homeDir); err != nil {
			return answerResult{}, meta, "gemini-custom-text-failed", err
		}
		if err = sendKey(ctx, cli, socket, wl, pane, p.Token, "Enter", true); err != nil {
			return answerResult{}, meta, "gemini-custom-enter-failed", err
		}
		return answerResult{Status: "answered", PaneID: pane, PromptID: pid}, meta, "answered", nil
	}
	if normalizeAgent(agent) == "gemini" {
		changed, exited := waitGeminiMenuChange(ctx, cli, socket, wl, pane, pid, 5*time.Second, homeDir)
		if exited {
			return answerResult{Status: "answered", PaneID: pane, PromptID: pid, Exited: true}, meta, "answered-exited", nil
		}
		if !changed {
			return answerResult{}, meta, "gemini-menu-not-changed", errors.New("agent-not-started")
		}
	}
	if text != "" {
		if strings.EqualFold(agent, "claude") {
			deadline, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			stableIdle := time.Time{}
			var lastNow targetPane
			var lastScreen string
			var lastMenu bool
			for {
				now, e := readTargetWithHired(deadline, cli, socket, wl, pane, homeDir)
				curScreen, _ := readScreen(deadline, cli, socket, wl, pane, p.Token, 40)
				_, stillMenu := parseScreen(agent, curScreen)
				if now.HasRawTarget {
					lastNow = now
				}
				if curScreen != "" {
					lastScreen = curScreen
					lastMenu = stillMenu
				}
				if e == nil && now.Status == "idle" && !stillMenu {
					if stableIdle.IsZero() {
						stableIdle = time.Now()
					}
					if time.Since(stableIdle) >= 300*time.Millisecond {
						break
					}
				} else {
					stableIdle = time.Time{}
				}
				if e == nil && now.Status == "exited" {
					if lastNow.HasRawTarget {
						meta.hasTarget = true
						meta.target = lastNow
					}
					if lastScreen != "" {
						meta.hasScreen = true
						meta.screen = lastScreen
						meta.menu = lastMenu
					}
					return answerResult{}, meta, "claude-wait-exited", errors.New("pane-exited")
				}
				if deadline.Err() != nil {
					if lastNow.HasRawTarget {
						meta.hasTarget = true
						meta.target = lastNow
					}
					if lastScreen != "" {
						meta.hasScreen = true
						meta.screen = lastScreen
						meta.menu = lastMenu
					}
					return answerResult{}, meta, "claude-wait-timeout", errors.New("agent-busy")
				}
				time.Sleep(200 * time.Millisecond)
			}
			baseline, _ := readScreen(deadline, cli, socket, wl, pane, p.Token, 80)
			if baseline != "" {
				meta.screen = baseline
				meta.menu = false
			}
			sendDeadline, sendCancel := context.WithTimeout(ctx, 5*time.Second)
			defer sendCancel()
			for {
				err = sendText(sendDeadline, cli, socket, wl, pane, p.Token, text, false, true, baseline, false, homeDir)
				if err == nil {
					break
				}
				if err.Error() != "agent-busy" || sendDeadline.Err() != nil {
					if err.Error() == "agent-busy" {
						return answerResult{}, meta, "claude-send-busy-timeout", err
					}
					return answerResult{}, meta, "claude-send-failed", err
				}
				time.Sleep(300 * time.Millisecond)
			}
			if !waitForTurnStart(ctx, cli, socket, wl, pane, baseline, false, 5*time.Second, homeDir) {
				if paneHasExited(ctx, cli, socket, wl, pane, homeDir) {
					return answerResult{Status: "answered", PaneID: pane, PromptID: pid, Exited: true}, meta, "answered-exited", nil
				}
				return answerResult{}, meta, "claude-not-started", errors.New("agent-not-started")
			}
		} else {
			baseline, _ := readScreen(ctx, cli, socket, wl, pane, p.Token, 80)
			if baseline != "" {
				meta.screen = baseline
				_, meta.menu = parseScreen(agent, baseline)
			}
			codex := strings.EqualFold(agent, "codex")
			if codex && codexComposerNotEmpty(baseline) {
				return answerResult{}, meta, "codex-composer-not-empty", errors.New("composer-not-empty")
			}
			if err = sendText(ctx, cli, socket, wl, pane, p.Token, text, codex, false, baseline, true, homeDir); err != nil {
				if errors.Is(err, errPaneExitedAfterAnswer) || paneHasExited(ctx, cli, socket, wl, pane, homeDir) {
					return answerResult{Status: "answered", PaneID: pane, PromptID: pid, Exited: true}, meta, "answered-exited", nil
				}
				if err.Error() == "agent-busy" {
					return answerResult{}, meta, "menu-send-text-busy", err
				}
				return answerResult{}, meta, "menu-send-text-failed", err
			}
			if !codex && !waitForTurnStart(ctx, cli, socket, wl, pane, baseline, true, 5*time.Second, homeDir) {
				if paneHasExited(ctx, cli, socket, wl, pane, homeDir) {
					return answerResult{Status: "answered", PaneID: pane, PromptID: pid, Exited: true}, meta, "answered-exited", nil
				}
				return answerResult{}, meta, "menu-agent-not-started", errors.New("agent-not-started")
			}
		}
	}
	return answerResult{Status: "answered", PaneID: pane, PromptID: pid}, meta, "answered", nil
}

func waitForCodexLockToChange(parent context.Context, cli, socket, wl, pane, token string, timeout time.Duration) bool {
	deadline, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	for deadline.Err() == nil {
		screen, err := readScreen(deadline, cli, socket, wl, pane, token, 80)
		if err == nil && control.ParseCodexScreen(screen).Kind != control.CodexScreenSessionLocked {
			return true
		}
		sleepWaitBackoff(deadline, 100*time.Millisecond)
	}
	return false
}

func isCodexTrustPrompt(agent string, prompt screenPrompt) bool {
	return normalizeAgent(agent) == "codex" && strings.HasPrefix(prompt.IDSource, "codex-folder-access\x00")
}

func confirmCodexMenuAnswer(ctx context.Context, cli, socket, wl, pane, token, expectedID string, selected int, timeout time.Duration) error {
	if waitForPromptToDisappear(ctx, cli, socket, wl, pane, token, "codex", expectedID, timeout) {
		return nil
	}
	screen, err := readScreen(ctx, cli, socket, wl, pane, token, 80)
	if err != nil {
		return errPromptNotAnswered
	}
	current, active := promptForScreen("codex", screen, true)
	if !active || promptID(current) != expectedID {
		return nil
	}
	if current.Selected != selected {
		return errPromptNotAnswered
	}
	if err := sendKey(ctx, cli, socket, wl, pane, token, "Enter", true); err != nil {
		return err
	}
	if !waitForPromptToDisappear(ctx, cli, socket, wl, pane, token, "codex", expectedID, timeout) {
		return errPromptNotAnswered
	}
	return nil
}

func waitForPromptToDisappear(parent context.Context, cli, socket, wl, pane, token, agent, expectedID string, timeout time.Duration) bool {
	deadline, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	for deadline.Err() == nil {
		screen, err := readScreen(deadline, cli, socket, wl, pane, token, 80)
		if err == nil {
			prompt, active := parseScreen(agent, screen)
			if !active || promptID(prompt) != expectedID {
				return true
			}
		}
		sleepWaitBackoff(deadline, 100*time.Millisecond)
	}
	return false
}

// compile-time use of the existing transcript parser without exposing transcript payloads.
