package control

import "strings"

type CodexScreenKind string

const (
	CodexScreenUnknown       CodexScreenKind = "unknown"
	CodexScreenEmptyInput    CodexScreenKind = "empty-input"
	CodexScreenInputWithText CodexScreenKind = "input-with-text"
	CodexScreenRunning       CodexScreenKind = "running"
	CodexScreenPermission    CodexScreenKind = "permission-menu"
	CodexScreenComputerUse   CodexScreenKind = "computer-use-menu"
	CodexScreenInterrupted   CodexScreenKind = "interrupted"
)

type CodexScreen struct {
	Kind          CodexScreenKind
	InputText     string
	CodexComposer bool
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

// ParseCodexScreen recognizes only the Codex screen states safe for stage-one
// prompt recovery. Unknown screens must never receive input.
func ParseCodexScreen(text string) CodexScreen {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	visible := make([]string, 0, 12)
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			visible = append(visible, line)
		}
	}
	if len(visible) > 12 {
		visible = visible[len(visible)-12:]
	}
	lowerLines := make([]string, len(visible))
	codexPlaceholder := false
	emptyInputIndex, inputIndex := -1, -1
	inputText := ""
	for i, line := range visible {
		lowerLine := strings.ToLower(line)
		lowerLines[i] = lowerLine
		if line == "›" {
			emptyInputIndex = i
			inputIndex = i
			inputText = ""
			continue
		}
		if strings.HasPrefix(line, "› ") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "› "))
			if value == "Ask Codex to do anything" {
				emptyInputIndex = i
				inputIndex = i
				inputText = ""
				codexPlaceholder = true
			} else if value != "" && !isCodexMenuChoice(value) {
				inputIndex = i
				inputText = value
			}
		}
	}
	lower := strings.Join(lowerLines, "\n")

	// A menu above the current composer belongs to history, not the active screen.
	menuIndex, menuKind := codexMenuIndex(lowerLines)
	if menuIndex >= 0 && (emptyInputIndex < 0 || menuIndex > emptyInputIndex) {
		return CodexScreen{Kind: menuKind}
	}

	runningIndex := -1
	for i, line := range lowerLines {
		if strings.Contains(line, "esc to interrupt") {
			runningIndex = i
		}
	}
	if runningIndex >= 0 && (emptyInputIndex < 0 || abs(runningIndex-emptyInputIndex) <= 3) {
		return CodexScreen{Kind: CodexScreenRunning}
	}

	if emptyInputIndex >= 0 && emptyInputIndex >= inputIndex {
		codexFooter := false
		for i := emptyInputIndex + 1; i < len(lowerLines); i++ {
			if strings.Contains(lowerLines[i], "codex") {
				codexFooter = true
			}
		}
		return CodexScreen{Kind: CodexScreenEmptyInput, CodexComposer: codexPlaceholder || codexFooter}
	}
	if inputIndex >= 0 {
		return CodexScreen{Kind: CodexScreenInputWithText, InputText: inputText}
	}
	if strings.Contains(lower, "conversation interrupted") {
		return CodexScreen{Kind: CodexScreenInterrupted}
	}
	return CodexScreen{Kind: CodexScreenUnknown}
}

// ParseCodexMenu recognizes only active menus in the lower screen region.
func ParseCodexMenu(text string) *ScreenMenu {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	visible := make([]string, 0, 12)
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			visible = append(visible, line)
		}
	}
	if len(visible) > 12 {
		visible = visible[len(visible)-12:]
	}
	low := make([]string, len(visible))
	for i, line := range visible {
		low[i] = strings.ToLower(line)
	}
	idx, kind := codexMenuIndex(low)
	if idx < 0 {
		return nil
	}
	menu := &ScreenMenu{Kind: string(kind)}
	questionStarted := false
	optionsStarted := false
	for _, line := range visible[idx:] {
		l := strings.ToLower(line)
		trimmed := strings.TrimLeft(line, "›> ")
		if isCodexMenuChoice(trimmed) {
			optionsStarted = true
			key, label := trimmed[:1], strings.TrimSpace(trimmed[2:])
			lowerLabel := strings.ToLower(label)
			safe := kind != CodexScreenComputerUse || lowerLabel == "allow" || lowerLabel == "cancel" || strings.HasPrefix(lowerLabel, "allow (") || strings.HasPrefix(lowerLabel, "cancel (")
			menu.Options = append(menu.Options, ScreenOption{Key: key, Label: label, Shortcut: menuShortcut(label), Safe: safe, Selected: strings.HasPrefix(strings.TrimSpace(line), "›")})
			continue
		}
		if optionsStarted {
			break
		}
		if strings.Contains(l, "enter to submit") || strings.Contains(l, "press enter to confirm") {
			continue
		}
		isTitle := strings.Contains(l, "would you like to run") || strings.Contains(l, "allow computer use to use") ||
			strings.HasPrefix(l, "allow this") || strings.Contains(l, "review requested")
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
	if menu.Question == "" || len(menu.Options) == 0 {
		return nil
	}
	menu.Question = clampMenuQuestion(menu.Question, 500)
	return menu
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
	if strings.Contains(joined, "computer use") && strings.Contains(joined, "allow") && strings.Contains(joined, "cancel") {
		return lastLineContaining(lines, "computer use"), CodexScreenComputerUse
	}
	for i, line := range lines {
		if strings.Contains(line, "would you like to run the following command") ||
			strings.Contains(line, "action required") && strings.Contains(joined, "would you like to run") {
			return i, CodexScreenPermission
		}
		if strings.Contains(line, "enter to submit") && strings.Contains(joined, "esc to cancel") || strings.Contains(line, "press enter to confirm") {
			if title := lastMenuTitleBefore(lines, i); title >= 0 {
				return title, CodexScreenPermission
			}
			return i, CodexScreenPermission
		}
	}
	return -1, CodexScreenUnknown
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

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
