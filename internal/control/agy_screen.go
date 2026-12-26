package control

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

const (
	agyPermissionMenu = "agy-permission"
	agyCommandMenu    = "agy-command"
	agyFileEditMenu   = "agy-file-edit"
)

// ParseAgyMenu recognizes the active permission and file-edit menus shown by
// Antigravity. It retains only the question, a file basename when present, and
// the displayed options; the rest of the terminal screen is discarded.
func ParseAgyMenu(text string) *ScreenMenu {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	visible := make([]string, 0, 40)
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			visible = append(visible, line)
		}
	}
	if len(visible) > 40 {
		visible = visible[len(visible)-40:]
	}

	titleIndex, kind := -1, ""
	for i, line := range visible {
		lower := strings.ToLower(strings.TrimSpace(line))
		switch {
		case strings.Contains(lower, "grant requested permission?"):
			titleIndex, kind = i, agyPermissionMenu
		case strings.Contains(lower, "run this command?") || strings.Contains(lower, "would you like to run this command?"):
			titleIndex, kind = i, agyCommandMenu
		case strings.Contains(lower, "allow creation of this file?") ||
			strings.Contains(lower, "accept this file edit?") || strings.Contains(lower, "accept this file?"):
			titleIndex, kind = i, agyFileEditMenu
		}
	}
	if titleIndex < 0 {
		return nil
	}

	question := strings.TrimSpace(visible[titleIndex])
	switch kind {
	case agyCommandMenu:
		if detail := agyMenuDetailBefore(visible, titleIndex, "requesting permission for:"); detail != "" {
			question += "\n" + detail
		}
	case agyFileEditMenu:
		if name := agyFileNameBefore(visible, titleIndex); name != "" {
			question += "\nFile: " + name
		}
	}

	menu := &ScreenMenu{Kind: kind, Question: clampMenuQuestion(question, 500)}
	optionsStarted := false
	for _, raw := range visible[titleIndex+1:] {
		trimmed := strings.TrimSpace(raw)
		lower := strings.ToLower(trimmed)
		if optionsStarted && (strings.Contains(lower, "navigate") || strings.Contains(lower, "esc to cancel") || strings.Contains(lower, "tab amend")) {
			break
		}
		key, label, ok := agyMenuOption(raw)
		if !ok {
			if optionsStarted {
				break
			}
			continue
		}
		optionsStarted = true
		selected := strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "›") || strings.HasPrefix(trimmed, "●")
		// Match Codex: Safe means this is a recognized choice on a supported
		// confirmation menu, not that the choice itself is non-destructive.
		menu.Options = append(menu.Options, ScreenOption{Key: key, Label: label, Safe: true, Selected: selected})
	}
	if len(menu.Options) < 2 || selectedAgyOption(menu.Options) < 0 {
		return nil
	}
	for i, option := range menu.Options {
		if option.Key != string(rune('1'+i)) {
			return nil
		}
	}
	return menu
}

func agyMenuOption(raw string) (key, label string, ok bool) {
	trimmed := strings.TrimLeft(strings.TrimSpace(raw), ">›● ")
	if len(trimmed) < 4 || trimmed[0] < '1' || trimmed[0] > '9' || trimmed[1:3] != ". " {
		return "", "", false
	}
	label = strings.TrimSpace(trimmed[3:])
	if label == "" {
		return "", "", false
	}
	return trimmed[:1], label, true
}

func agyMenuDetailBefore(lines []string, titleIndex int, marker string) string {
	for i := titleIndex - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(strings.ToLower(line), marker) {
			if i+1 < titleIndex {
				line += "\n" + strings.TrimSpace(lines[i+1])
			}
			return line
		}
	}
	return ""
}

func agyFileNameBefore(lines []string, titleIndex int) string {
	for i := titleIndex - 1; i >= 0; i-- {
		fields := strings.Fields(strings.TrimSpace(lines[i]))
		if len(fields) == 0 {
			continue
		}
		for _, field := range fields {
			if strings.HasPrefix(field, "+") && len(field) > 1 && field[1] >= '0' && field[1] <= '9' {
				name := filepath.Base(strings.Trim(fields[0], "`\"'"))
				if name != "." && name != string(filepath.Separator) {
					return name
				}
			}
		}
	}
	return ""
}

func selectedAgyOption(options []ScreenOption) int {
	selected := -1
	for i, option := range options {
		if option.Selected {
			if selected >= 0 {
				return -1
			}
			selected = i
		}
	}
	return selected
}

func sameAgyMenu(a, b ScreenMenu) bool {
	if a.Kind != b.Kind || a.Question != b.Question || len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		x, y := a.Options[i], b.Options[i]
		if x.Key != y.Key || x.Label != y.Label || x.Safe != y.Safe {
			return false
		}
	}
	return true
}

// InspectAgyMenu requires a live local Antigravity pane waiting for input.
func InspectAgyMenu(parent context.Context, sessionID string) (*ScreenMenu, Result) {
	record, target, cli, result := findZenttyPane(parent, Request{SessionID: sessionID, Tool: "antigravity"})
	if !result.OK {
		return nil, result
	}
	if target.AgentTool != "" && !matchesZenttyTool(target.AgentTool, "Antigravity") {
		return nil, Result{Reason: "not-in-office"}
	}
	if target.AgentStatus != "needs-input" && target.AgentStatus != "running" {
		return nil, Result{Reason: "not-needs-input"}
	}
	screen, err := readCodexScreen(parent, cli, record)
	if err != nil {
		return nil, codexScreenFailure(parent, "screen-unknown")
	}
	if parent.Err() != nil {
		return nil, Result{Reason: "timeout"}
	}
	menu := ParseAgyMenu(screen)
	if menu == nil {
		return nil, codexScreenFailure(parent, "no-menu")
	}
	return menu, Result{OK: true}
}

// AnswerAgyMenu rechecks the active menu before each navigation key and after
// confirming. Only a still-visible, identical menu can receive the answer.
func AnswerAgyMenu(parent context.Context, sessionID string, expected ScreenMenu, optionLabel string) Result {
	record, target, cli, result := findZenttyPane(parent, Request{SessionID: sessionID, Tool: "antigravity"})
	if !result.OK {
		return result
	}
	if target.AgentTool != "" && !matchesZenttyTool(target.AgentTool, "Antigravity") {
		return Result{Reason: "not-in-office"}
	}
	screen, err := readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "screen-unknown")
	}
	current := ParseAgyMenu(screen)
	if current == nil || !sameAgyMenu(*current, expected) {
		return codexScreenFailure(parent, "screen-changed")
	}
	targetIndex := -1
	for i, option := range current.Options {
		if option.Label == optionLabel && option.Safe {
			targetIndex = i
			break
		}
	}
	if targetIndex < 0 {
		return Result{Reason: "bad-option"}
	}
	selected := selectedAgyOption(current.Options)
	if selected < 0 {
		return Result{Reason: "screen-unknown"}
	}
	for steps := 0; selected != targetIndex; steps++ {
		if steps >= len(current.Options) {
			return Result{Reason: "screen-unknown"}
		}
		key := "Down"
		if targetIndex < selected {
			key = "Up"
		}
		if result := sendScreenMenuKey(parent, cli, record, key); !result.OK {
			return result
		}
		time.Sleep(120 * time.Millisecond)
		screen, err = readCodexScreen(parent, cli, record)
		if err != nil {
			return codexScreenFailure(parent, "screen-unknown")
		}
		if parent.Err() != nil {
			return Result{Reason: "timeout"}
		}
		current = ParseAgyMenu(screen)
		if current == nil || !sameAgyMenu(*current, expected) {
			return codexScreenFailure(parent, "screen-changed")
		}
		selected = selectedAgyOption(current.Options)
	}
	screen, err = readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "screen-unknown")
	}
	current = ParseAgyMenu(screen)
	if current == nil || !sameAgyMenu(*current, expected) || selectedAgyOption(current.Options) != targetIndex {
		return codexScreenFailure(parent, "screen-changed")
	}
	if result := sendScreenMenuKey(parent, cli, record, "Enter"); !result.OK {
		return result
	}
	time.Sleep(150 * time.Millisecond)
	screen, err = readCodexScreen(parent, cli, record)
	if err != nil {
		return codexScreenFailure(parent, "screen-unknown")
	}
	if parent.Err() != nil {
		return Result{Reason: "timeout"}
	}
	if ParseAgyMenu(screen) != nil {
		return Result{Reason: "screen-not-dismissed"}
	}
	return Result{OK: true}
}

func sendScreenMenuKey(parent context.Context, cli string, record zentty.PaneRecord, key string) Result {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "pane", "send-key", "--force", "--pane-id="+record.PaneID, "--pane-token="+record.Token, key)
	cmd.Env = zentty.CommandEnv(record.Socket)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Result{Reason: "timeout"}
		}
		return Result{Reason: "pane-unavailable"}
	}
	return Result{OK: true}
}
