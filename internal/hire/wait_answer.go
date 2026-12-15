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
	"sort"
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
}
type WaitResult struct {
	Event     string       `json:"event"`
	PaneID    string       `json:"paneId"`
	Agent     string       `json:"agent,omitempty"`
	TS        string       `json:"ts"`
	PromptID  string       `json:"promptId,omitempty"`
	Question  string       `json:"question,omitempty"`
	Command   string       `json:"command,omitempty"`
	Options   []WaitOption `json:"options,omitempty"`
	LastReply string       `json:"lastReply"`
	Screen    string       `json:"screen"`
}
type answerResult struct {
	Status   string `json:"status"`
	PaneID   string `json:"paneId"`
	PromptID string `json:"promptId,omitempty"`
	Exited   bool   `json:"exited,omitempty"`
}

var errPaneExitedAfterAnswer = errors.New("pane-exited-after-answer")

type ScreenError struct {
	Reason string
	Screen string
}

func (e *ScreenError) Error() string      { return e.Reason }
func (e *ScreenError) ScreenText() string { return e.Screen }

type targetPane struct {
	ID        string `json:"id"`
	Worklane  string `json:"worklaneID"`
	Token     string `json:"controlToken"`
	Status    string `json:"agentStatus"`
	Agent     string `json:"agentTool"`
	SessionID string `json:"sessionId"`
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
	if agent == "gemini" {
		if p, ok := parseGeminiMenu(screen); ok {
			return p, true
		}
	}
	if agent == "agy" || agent == "antigravity" {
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
	commands := geminiCommandBlock(rows, innerOpen, innerClose)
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

func geminiCommandBlock(rows []string, open, close int) string {
	width := utf8.RuneCountInString(rows[open]) - 2
	var commands []string
	previousWidth := 0
	for i := open + 1; i < close; i++ {
		line := strings.TrimSpace(rows[i])
		if line == "" {
			continue
		}
		if len(commands) > 0 && width > 0 && previousWidth >= width-4 {
			commands[len(commands)-1] += " " + line
		} else {
			commands = append(commands, line)
		}
		previousWidth = utf8.RuneCountInString(line)
	}
	return strings.Join(commands, "\n")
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
		return targetPane{}, errors.New("zentty-failed")
	}
	var rows []targetPane
	if json.Unmarshal(b, &rows) != nil {
		return targetPane{}, errors.New("zentty-failed")
	}
	for _, p := range rows {
		if p.ID == pane {
			if err := validateTargetPane(p, wl); err != nil {
				return p, err
			}
			if p.SessionID == "" {
				p.SessionID = sessionForPane(pane)
			}
			return p, nil
		}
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
	}
	return targetPane{}, errors.New("pane-exited")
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
	records := zentty.ReadPaneRecords(filepath.Join(office, zentty.DirName))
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
		return "", errors.New("zentty-failed")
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
		if strings.Contains(lower, "mid-turn") || strings.Contains(lower, "approval") || strings.Contains(lower, "decision") || strings.Contains(lower, "prompt") {
			return errors.New("agent-busy")
		}
		return errors.New("zentty-failed")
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
func sendText(ctx context.Context, cli, socket, wl, pane, token, text string, codex, force bool, baseline string, allowMenuChange bool) error {
	if baseline == "" {
		baseline, _ = readScreen(ctx, cli, socket, wl, pane, token, 80)
	}
	if codex {
		return sendCodexText(ctx, cli, socket, wl, pane, token, text, baseline, allowMenuChange, 1500*time.Millisecond, 5*time.Second)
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

func sendCodexText(ctx context.Context, cli, socket, wl, pane, token, text, baseline string, allowMenuChange bool, pause, startTimeout time.Duration) error {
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
			if paneHasExited(ctx, cli, socket, wl, pane) {
				return errPaneExitedAfterAnswer
			}
			return err
		}
		started, exited := waitForTurnStartOrExit(ctx, cli, socket, wl, pane, baseline, allowMenuChange, startTimeout)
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

func paneHasExited(ctx context.Context, cli, socket, wl, pane string) bool {
	p, err := readTarget(ctx, cli, socket, wl, pane)
	return (err != nil && err.Error() == "pane-exited") || (err == nil && p.Status == "exited")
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

func RunWait(ctx context.Context, cli, socket, wl, pane string, tail int, timeout time.Duration, emit func(WaitResult) error) error {
	if !validPaneID(pane) {
		return errors.New("invalid-pane")
	}
	if tail < 1 || tail > 500 {
		tail = 40
	}
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	noAgentSince := time.Time{}
	for {
		p, err := readTarget(deadline, cli, socket, wl, pane)
		if err != nil {
			if deadline.Err() != nil {
				return emitTimeout(emit, pane)
			}
			if err.Error() == "no-agent" && p.ID == pane && p.Agent == "" && p.Token != "" {
				if noAgentSince.IsZero() {
					noAgentSince = time.Now()
				}
				if time.Since(noAgentSince) >= 20*time.Second {
					return err
				}
				sleepWaitBackoff(deadline, 700*time.Millisecond)
				continue
			}
			if err.Error() == "pane-exited" {
				r := WaitResult{Event: "exited", PaneID: pane, TS: time.Now().UTC().Format(time.RFC3339Nano), LastReply: "", Screen: ""}
				e := emit(r)
				if e == ErrWaitContinue {
					return errors.New("pane-exited")
				}
				return e
			}
			return err
		}
		noAgentSince = time.Time{}
		if p.Status == "exited" {
			if e := emitWait(emit, deadline, pane, p, "exited", tail, cli, socket, wl); e == ErrWaitContinue {
				return errors.New("pane-exited")
			} else {
				return e
			}
		}
		screen, _ := readScreen(deadline, cli, socket, wl, pane, p.Token, maxInt(tail, 80))
		prompt, hasPrompt := promptForScreen(p.Agent, screen, p.Status == "needs-input")
		if hasPrompt || p.Status == "needs-input" {
			if e := emitWait(emit, deadline, pane, p, "waiting", tail, cli, socket, wl); e == ErrWaitContinue {
				waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
				if deadline.Err() != nil {
					return emitTimeout(emit, pane)
				}
				continue
			} else {
				return e
			}
		}
		if p.Status == "idle" {
			if e := emitWait(emit, deadline, pane, p, "idle", tail, cli, socket, wl); e == ErrWaitContinue {
				waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
				if deadline.Err() != nil {
					return emitTimeout(emit, pane)
				}
				continue
			} else {
				return e
			}
		}
		if deadline.Err() != nil {
			return emitTimeout(emit, pane)
		}
		waitForPaneEvents(deadline, cli, socket, wl, pane, p.Token)
		if deadline.Err() != nil {
			return emitTimeout(emit, pane)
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

func emitTimeout(emit func(WaitResult) error, pane string) error {
	_ = emit(WaitResult{Event: "timeout", PaneID: pane, TS: time.Now().UTC().Format(time.RFC3339Nano)})
	return context.DeadlineExceeded
}
func emitWait(emit func(WaitResult) error, ctx context.Context, pane string, p targetPane, event string, tail int, cli, socket, wl string) error {
	screen, _ := readScreen(ctx, cli, socket, wl, pane, p.Token, tail)
	fullScreen := screen
	if full, err := readScreen(ctx, cli, socket, wl, pane, p.Token, maxInt(tail, 80)); err == nil {
		fullScreen = full
	}
	res := WaitResult{Event: event, PaneID: pane, Agent: normalizeAgent(p.Agent), TS: time.Now().UTC().Format(time.RFC3339Nano), LastReply: lastReply(p, fullScreen), Screen: screen}
	if event == "waiting" {
		if prompt, ok := promptForScreen(p.Agent, fullScreen, true); ok {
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
	if p.SessionID != "" {
		home, err := os.UserHomeDir()
		if err == nil {
			var paths []string
			switch normalizeAgent(p.Agent) {
			case "claude":
				roots, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*"))
				for _, r := range roots {
					paths = append(paths, filepath.Join(r, p.SessionID+".jsonl"))
				}
			case "codex":
				_ = filepath.WalkDir(filepath.Join(home, ".codex", "sessions"), func(path string, d os.DirEntry, e error) error {
					if e == nil && !d.IsDir() && strings.HasPrefix(d.Name(), "rollout-") && strings.HasSuffix(d.Name(), "-"+p.SessionID+".jsonl") {
						paths = append(paths, path)
					}
					return nil
				})
			case "agy":
				conversation := strings.TrimPrefix(p.SessionID, "antigravity:")
				root := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
				seen := 0
				_ = filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
					if e != nil {
						return nil
					}
					seen++
					if seen > 20000 {
						return filepath.SkipAll
					}
					if d.IsDir() {
						return nil
					}
					name := d.Name()
					if name != "transcript.jsonl" && name != "transcript_full.jsonl" {
						return nil
					}
					rel, _ := filepath.Rel(root, path)
					if conversation != "" && (strings.Contains(rel, conversation) || strings.HasSuffix(filepath.Dir(path), conversation)) {
						paths = append(paths, path)
					}
					return nil
				})
			}
			sort.Strings(paths)
			for i := len(paths) - 1; i >= 0; i-- {
				if normalizeAgent(p.Agent) == "agy" {
					if reply := transcript.LastAgyReply(paths[i], home); reply != "" {
						return reply
					}
					continue
				}
				entries := transcriptRead(paths[i], home, p.Agent)
				if entries != "" {
					return entries
				}
			}
		}
	}
	if normalizeAgent(p.Agent) == "codex" {
		if reply := lastCodexReply(screen); reply != "" {
			return reply
		}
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

func waitForTurnStart(parent context.Context, cli, socket, wl, pane, baseline string, allowMenuChange bool, timeout time.Duration) bool {
	started, _ := waitForTurnStartOrExit(parent, cli, socket, wl, pane, baseline, allowMenuChange, timeout)
	return started
}

func waitForTurnStartOrExit(parent context.Context, cli, socket, wl, pane, baseline string, allowMenuChange bool, timeout time.Duration) (bool, bool) {
	deadline, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	for deadline.Err() == nil {
		p, err := readTarget(deadline, cli, socket, wl, pane)
		if err != nil && err.Error() == "pane-exited" {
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

func waitGeminiMenuChange(parent context.Context, cli, socket, wl, pane, expectedPromptID string, timeout time.Duration) (bool, bool) {
	deadline, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	for deadline.Err() == nil {
		p, err := readTarget(deadline, cli, socket, wl, pane)
		if err != nil && err.Error() == "pane-exited" {
			return false, true
		}
		if err == nil {
			if p.Status == "exited" {
				return false, true
			}
			screen, screenErr := readScreen(deadline, cli, socket, wl, pane, p.Token, 80)
			if screenErr == nil {
				prompt, isMenu := parseGeminiMenu(screen)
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

func RunAnswer(ctx context.Context, cli, socket, wl, pane, agent string, promptExpected string, number int, text string, hasNumber, hasPrompt bool) (answerResult, error) {
	if !validPaneID(pane) {
		return answerResult{}, errors.New("invalid-pane")
	}
	p, err := readTarget(ctx, cli, socket, wl, pane)
	if err != nil {
		return answerResult{}, err
	}
	if agent == "" {
		agent = normalizeAgent(p.Agent)
	} else {
		agent = normalizeAgent(agent)
	}
	if os.Getenv("ZENTTY_PANE_ID") == pane {
		return answerResult{}, errors.New("own-pane")
	}
	if os.Getenv("AGENT_OFFICE_HIRED") == "1" {
		return answerResult{}, errors.New("hired-cannot-answer")
	}
	screen, err := readScreen(ctx, cli, socket, wl, pane, p.Token, 80)
	if err != nil {
		return answerResult{}, err
	}
	prompt, menu := promptForScreen(agent, screen, p.Status == "needs-input")
	if strings.EqualFold(agent, "codex") && !menu && codexComposerNotEmpty(screen) {
		return answerResult{}, errors.New("composer-not-empty")
	}
	pid := ""
	if menu {
		pid = promptID(prompt)
	}
	if hasPrompt && (!menu || pid != promptExpected) {
		return answerResult{}, errors.New("prompt-changed")
	}
	if menu && !hasNumber {
		return answerResult{}, errors.New("prompt-needs-option")
	}
	if !menu && hasNumber {
		return answerResult{}, errors.New("prompt-changed")
	}
	if !menu && p.Status != "idle" {
		return answerResult{}, errors.New("agent-busy")
	}
	if !menu {
		if strings.TrimSpace(text) == "" {
			return answerResult{}, errors.New("empty-text")
		}
		codex := strings.EqualFold(agent, "codex")
		if err := sendText(ctx, cli, socket, wl, pane, p.Token, text, codex, false, screen, false); err != nil {
			if errors.Is(err, errPaneExitedAfterAnswer) || paneHasExited(ctx, cli, socket, wl, pane) {
				return answerResult{Status: "answered", PaneID: pane, Exited: true}, nil
			}
			return answerResult{}, err
		}
		if !codex && !waitForTurnStart(ctx, cli, socket, wl, pane, screen, false, 5*time.Second) {
			if paneHasExited(ctx, cli, socket, wl, pane) {
				return answerResult{Status: "answered", PaneID: pane, Exited: true}, nil
			}
			return answerResult{}, errors.New("agent-not-started")
		}
		return answerResult{Status: "answered", PaneID: pane}, nil
	}
	idx := -1
	for i, o := range prompt.Options {
		if o.N == number {
			idx = i
			if text != "" && !o.Text {
				return answerResult{}, errors.New("option-takes-no-text")
			}
			break
		}
	}
	if idx < 0 {
		return answerResult{}, errors.New("bad-option")
	}
	for steps := 0; steps <= len(prompt.Options); steps++ {
		fresh, readErr := readScreen(ctx, cli, socket, wl, pane, p.Token, 80)
		if readErr != nil {
			return answerResult{}, readErr
		}
		current, ok := promptForScreen(agent, fresh, true)
		if !ok || promptID(current) != pid {
			return answerResult{}, errors.New("prompt-changed")
		}
		if current.Selected < 0 {
			return answerResult{}, errors.New("screen-unknown")
		}
		if current.Selected == idx {
			break
		}
		key := "Down"
		if current.Selected > idx {
			key = "Up"
		}
		if err = sendKey(ctx, cli, socket, wl, pane, p.Token, key, true); err != nil {
			return answerResult{}, err
		}
		time.Sleep(100 * time.Millisecond)
		if steps == len(prompt.Options) {
			return answerResult{}, errors.New("screen-unknown")
		}
	}
	fresh, readErr := readScreen(ctx, cli, socket, wl, pane, p.Token, 80)
	if readErr != nil {
		return answerResult{}, readErr
	}
	current, ok := promptForScreen(agent, fresh, true)
	if !ok || promptID(current) != pid || current.Selected != idx {
		return answerResult{}, errors.New("prompt-changed")
	}
	if err = sendKey(ctx, cli, socket, wl, pane, p.Token, "Enter", true); err != nil {
		return answerResult{}, err
	}
	if normalizeAgent(agent) == "gemini" {
		changed, exited := waitGeminiMenuChange(ctx, cli, socket, wl, pane, pid, 5*time.Second)
		if exited {
			return answerResult{Status: "answered", PaneID: pane, PromptID: pid, Exited: true}, nil
		}
		if !changed {
			return answerResult{}, errors.New("agent-not-started")
		}
	}
	if text != "" {
		if strings.EqualFold(agent, "claude") {
			deadline, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			stableIdle := time.Time{}
			for {
				now, e := readTarget(deadline, cli, socket, wl, pane)
				curScreen, _ := readScreen(deadline, cli, socket, wl, pane, p.Token, 40)
				_, stillMenu := parseScreen(agent, curScreen)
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
					return answerResult{}, errors.New("pane-exited")
				}
				if deadline.Err() != nil {
					return answerResult{}, errors.New("agent-busy")
				}
				time.Sleep(200 * time.Millisecond)
			}
			baseline, _ := readScreen(deadline, cli, socket, wl, pane, p.Token, 80)
			sendDeadline, sendCancel := context.WithTimeout(ctx, 5*time.Second)
			defer sendCancel()
			for {
				err = sendText(sendDeadline, cli, socket, wl, pane, p.Token, text, false, true, baseline, false)
				if err == nil {
					break
				}
				if err.Error() != "agent-busy" || sendDeadline.Err() != nil {
					return answerResult{}, err
				}
				time.Sleep(300 * time.Millisecond)
			}
			if !waitForTurnStart(ctx, cli, socket, wl, pane, baseline, false, 5*time.Second) {
				if paneHasExited(ctx, cli, socket, wl, pane) {
					return answerResult{Status: "answered", PaneID: pane, PromptID: pid, Exited: true}, nil
				}
				return answerResult{}, errors.New("agent-not-started")
			}
		} else {
			baseline, _ := readScreen(ctx, cli, socket, wl, pane, p.Token, 80)
			codex := strings.EqualFold(agent, "codex")
			if codex && codexComposerNotEmpty(baseline) {
				return answerResult{}, errors.New("composer-not-empty")
			}
			if err = sendText(ctx, cli, socket, wl, pane, p.Token, text, codex, false, baseline, true); err != nil {
				if errors.Is(err, errPaneExitedAfterAnswer) || paneHasExited(ctx, cli, socket, wl, pane) {
					return answerResult{Status: "answered", PaneID: pane, PromptID: pid, Exited: true}, nil
				}
				return answerResult{}, err
			}
			if !codex && !waitForTurnStart(ctx, cli, socket, wl, pane, baseline, true, 5*time.Second) {
				if paneHasExited(ctx, cli, socket, wl, pane) {
					return answerResult{Status: "answered", PaneID: pane, PromptID: pid, Exited: true}, nil
				}
				return answerResult{}, errors.New("agent-not-started")
			}
		}
	}
	return answerResult{Status: "answered", PaneID: pane, PromptID: pid}, nil
}

// compile-time use of the existing transcript parser without exposing transcript payloads.
