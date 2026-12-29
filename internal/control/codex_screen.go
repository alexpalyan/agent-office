package control

import (
	"regexp"
	"strings"
)

type CodexScreenKind string

const (
	CodexScreenUnknown       CodexScreenKind = "unknown"
	CodexScreenEmptyInput    CodexScreenKind = "empty-input"
	CodexScreenInputWithText CodexScreenKind = "input-with-text"
	CodexScreenRunning       CodexScreenKind = "running"
	CodexScreenPermission    CodexScreenKind = "permission-menu"
	CodexScreenComputerUse   CodexScreenKind = "computer-use-menu"
	CodexScreenSessionLocked CodexScreenKind = "session-locked-menu"
	CodexScreenInterrupted   CodexScreenKind = "interrupted"
)

type CodexScreen struct {
	Kind          CodexScreenKind
	InputText     string
	CodexComposer bool
	ComposerEmpty bool
}

type ScreenOption struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Shortcut string `json:"shortcut,omitempty"`
	Safe     bool   `json:"safe"`
	Selected bool   `json:"selected,omitempty"`
}
type ScreenMenu struct {
	Kind     string         `json:"kind"`
	Question string         `json:"question"`
	Options  []ScreenOption `json:"options"`
}

// Codex running status lines have an optional bullet, arbitrary title, and a
// timer with the interrupt hint; a background-terminal suffix may follow.
var codexRunningStatusPattern = regexp.MustCompile(`^(?:[•◦●]\s*)?.+\(\s*(?:\d+h(?:\s+\d+m)?(?:\s+\d+s)?|\d+m(?:\s+\d+s)?|\d+s)\s*[•·]\s*esc to interrupt\s*\)(?:\s*[•·]\s+.+)?$`)

// ParseCodexScreen recognizes only the Codex screen states safe for stage-one
// prompt recovery. Unknown screens must never receive input.
func ParseCodexScreen(text string) CodexScreen {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	visible := make([]string, 0, 12)
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			visible = append(visible, line)
		}
	}
	if len(visible) > 12 {
		visible = visible[len(visible)-12:]
	}
	lowerLines := make([]string, len(visible))
	for i, line := range visible {
		lowerLine := strings.ToLower(strings.TrimSpace(line))
		lowerLines[i] = lowerLine
	}
	lower := strings.Join(lowerLines, "\n")

	// A menu above the current composer belongs to history, not the active screen.
	menuIndex, menuKind := codexMenuIndex(lowerLines)
	if menuIndex >= 0 && menuKind == CodexScreenSessionLocked {
		return CodexScreen{Kind: menuKind}
	}
	composerIndex, _, _, _ := parseCodexComposer(visible, 0)
	if menuIndex >= 0 && (composerIndex < 0 || menuIndex > composerIndex) {
		return CodexScreen{Kind: menuKind}
	}

	runningIndex := -1
	for i, line := range lowerLines {
		if codexRunningStatusPattern.MatchString(line) {
			runningIndex = i
		}
	}
	if runningIndex >= 0 {
		inputIndex, inputText, empty, placeholder := parseCodexComposer(visible, runningIndex+1)
		if inputIndex < 0 || inputIndex-runningIndex <= 4 {
			return CodexScreen{Kind: CodexScreenRunning, ComposerEmpty: empty && inputIndex >= 0, InputText: inputText, CodexComposer: placeholder}
		}
	}
	inputIndex, inputText, empty, placeholder := parseCodexComposer(visible, 0)

	if empty && inputIndex >= 0 {
		codexFooter := false
		for i := inputIndex + 1; i < len(lowerLines); i++ {
			if strings.Contains(lowerLines[i], "codex") {
				codexFooter = true
			}
		}
		return CodexScreen{Kind: CodexScreenEmptyInput, CodexComposer: placeholder || codexFooter}
	}
	if inputIndex >= 0 {
		return CodexScreen{Kind: CodexScreenInputWithText, InputText: inputText}
	}
	if strings.Contains(lower, "conversation interrupted") {
		return CodexScreen{Kind: CodexScreenInterrupted}
	}
	return CodexScreen{Kind: CodexScreenUnknown}
}

// parseCodexComposer reads the prompt marker and any visually wrapped,
// indented continuation rows. The running status row is used as a boundary so
// a submitted steer in the transcript cannot be mistaken for the composer.
func parseCodexComposer(lines []string, start int) (index int, text string, empty, placeholder bool) {
	for i := start; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "›" {
			return i, "", true, false
		}
		if !strings.HasPrefix(line, "› ") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "› "))
		lowerValue := strings.ToLower(value)
		if strings.Contains(lowerValue, "review requested") || strings.Contains(lowerValue, "would you like to run") ||
			strings.Contains(lowerValue, "allow this") || strings.Contains(lowerValue, "allow computer use to use") ||
			strings.Contains(lowerValue, "what should codex do") {
			continue
		}
		if value == "Ask Codex to do anything" {
			return i, "", true, true
		}
		if value == "" || isCodexMenuChoice(value) {
			continue
		}
		parts := []string{value}
		for j := i + 1; j < len(lines); j++ {
			raw := lines[j]
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || strings.HasPrefix(trimmed, "›") || strings.Contains(strings.ToLower(trimmed), "esc to interrupt") ||
				strings.HasPrefix(trimmed, "GPT-") || strings.HasPrefix(trimmed, "gpt-") ||
				strings.HasPrefix(trimmed, "ctrl+") || strings.HasPrefix(trimmed, "Press ") {
				break
			}
			if len(raw) == len(strings.TrimLeft(raw, " \t")) {
				break
			}
			parts = append(parts, trimmed)
		}
		return i, strings.Join(parts, " "), false, false
	}
	return -1, "", false, false
}

func normalizeComposerText(value string) string { return strings.Join(strings.Fields(value), " ") }

// ParseCodexMenu recognizes only active menus in the lower screen region.
func ParseCodexMenu(text string) *ScreenMenu {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	visible := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			visible = append(visible, line)
		}
	}
	if len(visible) > 12 {
		visible = visible[len(visible)-12:]
	}
	tail := strings.Join(visible, "\n")
	if idx, kind := codexMenuIndex(strings.Split(strings.ToLower(tail), "\n")); idx >= 0 && kind == CodexScreenSessionLocked {
		question := strings.TrimSpace(visible[idx])
		question = strings.TrimPrefix(question, "🔒")
		question = strings.TrimSpace(question)
		if hint := strings.Index(strings.ToLower(question), "r to retry"); hint >= 0 {
			question = strings.TrimSpace(question[:hint])
		}
		question += "\n" + strings.TrimSpace(visible[idx+1])
		return &ScreenMenu{Kind: string(kind), Question: question, Options: []ScreenOption{
			{Key: "r", Label: "retry", Safe: true},
			{Key: "f", Label: "fork", Safe: true},
			{Key: "q", Label: "exit", Safe: true},
		}}
	}
	block, ok := activeCodexModalBlock(text)
	if !ok {
		lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
		visible := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				visible = append(visible, line)
			}
		}
		block = strings.Join(visible, "\n")
		if hasCodexInactiveTail(block) {
			return nil
		}
	}
	return parseCodexMenuBlock(block)
}

func hasCodexInactiveTail(text string) bool {
	lines := strings.Split(text, "\n")
	lastOption := -1
	for i, line := range lines {
		if isCodexMenuChoice(strings.TrimLeft(strings.TrimSpace(line), "›> ")) {
			lastOption = i
		}
	}
	if lastOption < 0 {
		return false
	}
	for _, raw := range lines[lastOption+1:] {
		if codexModalBoundary(strings.ToLower(strings.TrimSpace(raw))) {
			return true
		}
	}
	return false
}

func parseCodexMenuBlock(text string) *ScreenMenu {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	visible := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			visible = append(visible, line)
		}
	}
	low := make([]string, len(visible))
	for i, line := range visible {
		low[i] = strings.ToLower(strings.TrimSpace(line))
	}
	idx, kind := codexMenuIndex(low)
	if idx < 0 {
		return nil
	}
	menu := &ScreenMenu{Kind: string(kind)}
	questionStarted := false
	optionsStarted := false
	lastOptionIndent := -1
	for _, raw := range visible[idx:] {
		line := strings.TrimSpace(raw)
		l := strings.ToLower(line)
		trimmed := strings.TrimLeft(line, "›> ")
		if isCodexMenuChoice(trimmed) {
			optionsStarted = true
			key, label := trimmed[:1], strings.TrimSpace(trimmed[2:])
			lowerLabel := strings.ToLower(label)
			safe := kind != CodexScreenComputerUse || lowerLabel == "allow" || lowerLabel == "cancel" || strings.HasPrefix(lowerLabel, "allow (") || strings.HasPrefix(lowerLabel, "cancel (")
			menu.Options = append(menu.Options, ScreenOption{Key: key, Label: label, Shortcut: menuShortcut(label), Safe: safe, Selected: strings.HasPrefix(strings.TrimSpace(line), "›")})
			lastOptionIndent = len(raw) - len(strings.TrimLeft(raw, " \t"))
			continue
		}
		if optionsStarted {
			if codexMenuFooter(l) || codexModalBoundary(l) {
				break
			}
			indent := len(raw) - len(strings.TrimLeft(raw, " \t"))
			if len(menu.Options) > 0 && indent > lastOptionIndent {
				last := len(menu.Options) - 1
				menu.Options[last].Label = strings.TrimSpace(menu.Options[last].Label + " " + line)
				menu.Options[last].Shortcut = menuShortcut(menu.Options[last].Label)
				continue
			}
			break
		}
		if strings.Contains(l, "enter to submit") || strings.Contains(l, "press enter to confirm") {
			continue
		}
		isTitle := strings.Contains(l, "would you like to run") || strings.Contains(l, "would you like to send input") || strings.Contains(l, "allow computer use to use") ||
			strings.HasPrefix(l, "allow this") || strings.Contains(l, "review requested")
		if kind == CodexScreenPermission && !questionStarted && strings.HasSuffix(strings.TrimSpace(line), "?") {
			questionStarted = true
		}
		if isTitle {
			questionStarted = true
		}
		if questionStarted {
			if menu.Question != "" {
				menu.Question += "\n"
			}
			menu.Question += line
		}
	}
	if menu.Question == "" && len(visible) > idx {
		menu.Question = strings.Join(visible[idx:], "\n")
	}
	if menu.Question == "" {
		return nil
	}
	if len(menu.Options) == 0 {
		return nil
	}
	menu.Question = clampMenuQuestion(menu.Question, 500)
	return menu
}

func codexMenuFooter(line string) bool {
	return strings.Contains(line, "enter to submit") || strings.Contains(line, "press enter to confirm") || strings.Contains(line, "esc to cancel")
}

// ParseCodexModal identifies a Codex approval modal even when its options are
// malformed. ParseCodexMenu is the richer parser for recognized menus.
func ParseCodexModal(text string) *ScreenMenu {
	block, ok := activeCodexModalBlock(text)
	if !ok {
		return nil
	}
	if menu := parseCodexMenuBlock(block); menu != nil {
		return menu
	}
	lines := strings.Split(strings.ReplaceAll(block, "\r\n", "\n"), "\n")
	visible := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			visible = append(visible, strings.TrimSpace(line))
		}
	}
	lower := make([]string, len(visible))
	for i, line := range visible {
		lower[i] = strings.ToLower(line)
	}
	idx, kind := codexMenuIndex(lower)
	if idx < 0 {
		idx = firstModalQuestionOrOption(lower)
		kind = CodexScreenPermission
	}
	return &ScreenMenu{Kind: string(kind), Question: clampMenuQuestion(strings.Join(visible[idx:], "\n"), 500)}
}

func activeCodexModalBlock(text string) (string, bool) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	end := -1
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.ToLower(strings.TrimSpace(lines[i]))
		if strings.Contains(l, "press enter to confirm") || strings.Contains(l, "esc to cancel") {
			end = i
			break
		}
	}
	if end < 0 {
		return "", false
	}
	for _, raw := range lines[end+1:] {
		l := strings.ToLower(strings.TrimSpace(raw))
		if l == "" {
			continue
		}
		if codexModalBoundary(l) {
			return "", false
		}
	}
	start := end
	for start > 0 {
		l := strings.ToLower(strings.TrimSpace(lines[start-1]))
		if codexModalBoundary(l) {
			break
		}
		start--
	}
	return strings.Join(lines[start:end+1], "\n"), true
}

func codexModalBoundary(line string) bool {
	if isCodexMenuChoice(strings.TrimLeft(line, "›> ")) {
		return false
	}
	title := strings.TrimLeft(line, "›> ")
	if strings.HasSuffix(strings.TrimSpace(title), "?") || strings.Contains(title, "allow this") || strings.Contains(title, "review requested") || strings.Contains(title, "would you like to") || strings.Contains(title, "allow computer use to use") {
		return false
	}
	return line == "›" || strings.Contains(line, "ask codex to do anything") || strings.HasPrefix(line, "› ") || strings.Contains(line, "esc to interrupt") || strings.HasPrefix(line, "gpt-") || strings.HasPrefix(line, "codex ·") || strings.Contains(line, "model ·")
}

func firstModalQuestionOrOption(lines []string) int {
	for i, line := range lines {
		if strings.HasSuffix(strings.TrimSpace(line), "?") {
			return i
		}
	}
	for i, line := range lines {
		if isCodexMenuChoice(strings.TrimLeft(line, "›> ")) {
			return i
		}
	}
	return 0
}

func menuShortcut(label string) string {
	start := strings.LastIndex(label, "(")
	end := strings.LastIndex(label, ")")
	if start < 0 || end <= start+1 || strings.TrimSpace(label[end+1:]) != "" {
		return ""
	}
	key := strings.ToLower(strings.TrimSpace(label[start+1 : end]))
	if len(key) == 1 && key[0] >= 'a' && key[0] <= 'z' {
		return key
	}
	if key == "esc" {
		return "Escape"
	}
	return ""
}

func clampMenuQuestion(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max-1]) + "…"
}

func isCodexMenuChoice(value string) bool {
	return len(value) > 1 && value[0] >= '1' && value[0] <= '9' && value[1] == '.'
}

func codexMenuIndex(lines []string) (int, CodexScreenKind) {
	joined := strings.Join(lines, "\n")
	lockNotice := -1
	lockHint := -1
	for i, line := range lines {
		if strings.Contains(line, "this conversation is open in another app") {
			lockNotice = i
		}
		if strings.Contains(line, "retry") && strings.Contains(line, "fork") && strings.Contains(line, "exit") {
			lockHint = i
		}
	}
	if lockNotice >= 0 && lockHint > lockNotice && lockHint == len(lines)-1 {
		return lockNotice, CodexScreenSessionLocked
	}
	if strings.Contains(joined, "computer use") && strings.Contains(joined, "allow") && strings.Contains(joined, "cancel") {
		return lastLineContaining(lines, "computer use"), CodexScreenComputerUse
	}
	menuIndex, menuKind := -1, CodexScreenUnknown
	fallbackIndex, fallbackKind := -1, CodexScreenUnknown
	for i, line := range lines {
		if strings.Contains(line, "would you like to run the following command") ||
			strings.Contains(line, "action required") && strings.Contains(joined, "would you like to run") {
			menuIndex, menuKind = i, CodexScreenPermission
		}
		if strings.Contains(line, "enter to submit") && strings.Contains(joined, "esc to cancel") || strings.Contains(line, "press enter to confirm") || strings.Contains(line, "esc to cancel") {
			candidate := i
			if title := lastMenuTitleBefore(lines, i); title >= 0 {
				candidate = title
			} else {
				for j := i - 1; j >= 0; j-- {
					if strings.HasSuffix(strings.TrimSpace(lines[j]), "?") {
						candidate = j
						break
					}
				}
			}
			if candidate >= 0 && candidate > menuIndex {
				menuIndex, menuKind = candidate, CodexScreenPermission
			} else if fallbackIndex < 0 || candidate > fallbackIndex {
				fallbackIndex, fallbackKind = candidate, CodexScreenPermission
			}
		}
	}
	if menuIndex >= 0 {
		return menuIndex, menuKind
	}
	return fallbackIndex, fallbackKind
}

func lastMenuTitleBefore(lines []string, index int) int {
	for i := index - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "review requested") || strings.Contains(lines[i], "allow this") ||
			strings.Contains(lines[i], "allow computer use to use") || strings.Contains(lines[i], "what should codex do") {
			return i
		}
	}
	return -1
}

func lastLineContaining(lines []string, text string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], text) {
			return i
		}
	}
	return -1
}
