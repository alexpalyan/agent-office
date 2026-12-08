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

func isCodexMenuChoice(value string) bool {
	for _, n := range []string{"1.", "2.", "3.", "4."} {
		if strings.HasPrefix(value, n) {
			return true
		}
	}
	return false
}

func codexMenuIndex(lines []string) (int, CodexScreenKind) {
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "computer use") && strings.Contains(joined, "allow") && strings.Contains(joined, "cancel") {
		return lastLineContaining(lines, "computer use"), CodexScreenComputerUse
	}
	for i, line := range lines {
		if strings.Contains(line, "would you like to run the following command") ||
			(strings.Contains(line, "action required") && strings.Contains(joined, "would you like to run")) ||
			(strings.Contains(line, "enter to submit") && strings.Contains(joined, "esc to cancel")) ||
			strings.Contains(line, "press enter to confirm") {
			return i, CodexScreenPermission
		}
	}
	return -1, CodexScreenUnknown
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
