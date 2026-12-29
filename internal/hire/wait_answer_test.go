package hire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/transcript"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

const geminiPermissionThreeOptions = `╭──────────────────────────────────────────────────────────────╮
│ ? Shell  git checkout main                                   │
│ ╭──────────────────────────────────────────────────────────╮ │
│ │ export GIT_SSH_COMMAND=ssh                               │ │
│ │ git checkout main                                        │ │
│ │ git pull --ff-only                                       │ │
│ ╰──────────────────────────────────────────────────────────╯ │
│ Allow execution of [Shell]?                                  │
│                                                              │
│ ● 1. Allow once                                              │
│   2. Allow for this session                                  │
│   3. No, suggest changes (esc)                               │
╰──────────────────────────────────────────────────────────────╯`

const geminiPermissionWarningTwoOptions = `╭────────────────────────────────────────────────────────────────────────────────────╮
│ ? Shell  cp examples/release.yml .github/workflows/release.yml                     │
│ ╭────────────────────────────────────────────────────────────────────────────────╮ │
│ │ cp /home/user/project/examples/release.yml .github/workflows/release.yml       │ │
│ ╰────────────────────────────────────────────────────────────────────────────────╯ │
│                                                                                    │
│ ⚠  ⚠️ CRITICAL SECURITY WARNING: Untrusted Command Flags Detected                   │
│    The following flags/arguments were sourced from external untrusted input:       │
│      • /home/user/project/examples/release.yml                                     │
│    Carefully verify these flags before approving.                                  │
│                                                                                    │
│ Allow execution of [Shell]?                                                        │
│                                                                                    │
│ ● 1. Allow once                                                                    │
│   2. No, suggest changes (esc)                                                     │
╰────────────────────────────────────────────────────────────────────────────────────╯`

const geminiTrustFolderMenu = `╭─────────────────────────────────────────────╮
│ Answer Questions                           │
│ Which animal?                              │
│ ● 1. Cat                                   │
│   2. Dog                                   │
╰─────────────────────────────────────────────╯
 ╭────────────────────────────────────────────╮
 │ Do you trust the files in this folder?     │
 │                                            │
 │ Trusting a folder allows Gemini CLI to load local configurations. │
 │                                            │
 │ ● 1. Trust folder (/tmp/project)           │
 │   2. Trust parent folder (/tmp)            │
 │   3. Don't trust                           │
 ╰────────────────────────────────────────────╯`

func TestParseGeminiPermissionMenusAndStableIDs(t *testing.T) {
	first, ok := parseScreen("gemini", "old history A\n"+geminiPermissionThreeOptions)
	if !ok {
		t.Fatal("three-option Gemini permission menu was not parsed")
	}
	wantCommand := "export GIT_SSH_COMMAND=ssh\ngit checkout main\ngit pull --ff-only"
	if first.Command != wantCommand || len(first.Options) != 3 || first.Selected != 0 {
		t.Fatalf("first Gemini prompt = %#v", first)
	}
	if first.Options[0].N != 1 || first.Options[0].Label != "Allow once" || first.Options[1].N != 2 || first.Options[1].Label != "Allow for this session" || first.Options[2].N != 3 || first.Options[2].Label != "No, suggest changes (esc)" {
		t.Fatalf("first Gemini options = %#v", first.Options)
	}
	second, ok := parseScreen("gemini", "different old history\n"+geminiPermissionWarningTwoOptions)
	if !ok {
		t.Fatal("warning two-option Gemini menu was not parsed")
	}
	if len(second.Options) != 2 || second.Command != "cp /home/user/project/examples/release.yml .github/workflows/release.yml" || !strings.Contains(second.Question, "CRITICAL SECURITY WARNING") || !strings.Contains(second.Question, "Allow execution of [Shell]?") {
		t.Fatalf("second Gemini prompt = %#v", second)
	}
	if promptID(first) == promptID(second) {
		t.Fatal("different Gemini commands received the same prompt id")
	}
	changedSelection := strings.Replace(geminiPermissionThreeOptions, "● 1. Allow once", "  1. Allow once", 1)
	changedSelection = strings.Replace(changedSelection, "  2. Allow for this session", "● 2. Allow for this session", 1)
	third, ok := parseScreen("gemini", changedSelection)
	if !ok || promptID(first) != promptID(third) || third.Selected != 1 {
		t.Fatalf("selection changed stable prompt id: id1=%s id2=%s prompt=%#v", promptID(first), promptID(third), third)
	}
}

func TestGeminiTrustMenuOverridesAskUserInLastFrame(t *testing.T) {
	p, ok := parseScreen("gemini", geminiTrustFolderMenu)
	if !ok || p.Question != "Do you trust the files in this folder?" || len(p.Options) != 3 || p.Selected != 0 {
		t.Fatalf("trust menu=%#v ok=%t", p, ok)
	}
	if p.Options[0].N != 1 || p.Options[1].N != 2 || p.Options[2].N != 3 || !strings.HasPrefix(p.Options[0].Label, "Trust folder (") || p.Options[2].Label != "Don't trust" {
		t.Fatalf("trust options=%#v", p.Options)
	}
	if state := geminiScreenState(geminiTrustFolderMenu); state != geminiWaiting {
		t.Fatalf("trust menu state=%q, want waiting", state)
	}
	for name, stale := range map[string]string{
		"composer below menu":  geminiTrustFolderMenu + "\n> Type your message",
		"newer ask user frame": geminiTrustFolderMenu + "\n╭──────────────╮\n│ Answer Questions │\n│ Next? │\n│ 1. Yes │\n╰──────────────╯",
	} {
		if got, ok := parseGeminiTrustMenu(stale); ok {
			t.Errorf("stale trust frame remained active (%s): %#v", name, got)
		}
	}
	for name, broken := range map[string]string{
		"question": strings.Replace(geminiTrustFolderMenu, "Do you trust the files in this folder?", "Trust this project?", 1),
		"folder":   strings.Replace(geminiTrustFolderMenu, "Trust folder (/tmp/project)", "Trust this folder", 1),
		"parent":   strings.Replace(geminiTrustFolderMenu, "Trust parent folder (/tmp)", "Trust parent", 1),
		"refusal":  strings.Replace(geminiTrustFolderMenu, "Don't trust", "Cancel", 1),
	} {
		if got, ok := parseGeminiTrustMenu(broken); ok {
			t.Errorf("incomplete %s signal parsed as trust menu: %#v", name, got)
		}
	}
}

func TestParseAgyWorkspaceTrustMenu(t *testing.T) {
	const menu = `Accessing workspace:

/path/to/project

Do you trust the contents of this project?

Antigravity CLI requires permission to read, edit, and execute files here.

> Yes, I trust this folder
  No, exit

  ↑/↓ Navigate · enter Confirm`

	p, ok := parseScreen("agy", menu)
	if !ok || p.Question != "Do you trust the contents of this project?" || len(p.Options) != 2 || p.Selected != 0 {
		t.Fatalf("trust menu parsed=%#v ok=%t", p, ok)
	}
	if p.Options[0].N != 1 || p.Options[0].Label != "Yes, I trust this folder" || p.Options[1].N != 2 || p.Options[1].Label != "No, exit" {
		t.Fatalf("trust options = %#v", p.Options)
	}
	if got := dismissalOption(p.Options); got != 2 {
		t.Fatalf("dismissal option = %d, want 2", got)
	}
	for name, broken := range map[string]string{
		"question": strings.Replace(menu, "Do you trust the contents of this project?", "Trust this project?", 1),
		"yes":      strings.Replace(menu, "> Yes, I trust this folder", "> Yes", 1),
		"no":       strings.Replace(menu, "  No, exit", "  Cancel", 1),
		"footer":   strings.Replace(menu, "↑/↓ Navigate · enter Confirm", "Press enter", 1),
	} {
		if got, ok := parseScreen("agy", broken); ok {
			t.Errorf("incomplete %s signal parsed as menu: %#v", name, got)
		}
	}
}

func TestParseGeminiMenuIgnoresShortcutQuestionBelowFrame(t *testing.T) {
	withShortcutHint := geminiPermissionThreeOptions + "\n? for shortcuts"
	got, ok := parseScreen("gemini", withShortcutHint)
	want, wantOK := parseScreen("gemini", geminiPermissionThreeOptions)
	if !ok || !wantOK {
		t.Fatalf("Gemini menu parse with shortcut hint: got ok=%v, base ok=%v", ok, wantOK)
	}
	if got.Question != want.Question || got.Command != want.Command || promptID(got) != promptID(want) {
		t.Fatalf("shortcut hint changed menu parse: got %#v, want %#v", got, want)
	}
}

func TestGeminiPromptIDIgnoresHistoryAndUsesStableFallbackWindow(t *testing.T) {
	first, _ := parseScreen("gemini", "old history one\n"+geminiPermissionThreeOptions)
	second, _ := parseScreen("gemini", "unrelated different history\nmore old rows\n"+geminiPermissionThreeOptions)
	if promptID(first) != promptID(second) {
		t.Fatalf("Gemini prompt ID depended on preceding history: %s != %s", promptID(first), promptID(second))
	}
	unknownA := "history A\n" + strings.Join([]string{"line 1", "line 2", "line 3", "line 4", "line 5", "line 6", "line 7", "line 8", "line 9", "line 10", "line 11", "line 12", "line 13", "line 14", "unparsed menu"}, "\n")
	unknownB := "different history\n" + strings.Join([]string{"line 1", "line 2", "line 3", "line 4", "line 5", "line 6", "line 7", "line 8", "line 9", "line 10", "line 11", "line 12", "line 13", "line 14", "unparsed menu"}, "\n")
	fallbackA, okA := promptForScreen("codex", unknownA, true)
	fallbackB, okB := promptForScreen("codex", unknownB, true)
	if !okA || !okB || promptID(fallbackA) != promptID(fallbackB) {
		t.Fatalf("unparsed menu fallback IDs unstable: %#v %#v", fallbackA, fallbackB)
	}
}

func TestRunAnswerUsesStableFallbackPromptID(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	screen := "history that differs\n" + strings.Join([]string{"line 1", "line 2", "line 3", "line 4", "line 5", "line 6", "line 7", "line 8", "line 9", "line 10", "line 11", "line 12", "line 13", "line 14", "unparsed menu"}, "\n")
	cli := fakeTargetScreenCLI(t, screen, "Codex", "needs-input")
	prompt, ok := promptForScreen("codex", screen, true)
	if !ok {
		t.Fatal("fallback waiting prompt was not created")
	}
	_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", promptID(prompt), 1, "", true, true)
	if err == nil || err.Error() != "bad-option" {
		t.Fatalf("RunAnswer error=%v, want stable ID accepted before unknown option", err)
	}
}

func TestGeminiCommandBlockJoinsWrappedRows(t *testing.T) {
	rows := []string{"╭──────────────────╮", "averylongcommandX", "continuation", "git pull", "╰──────────────────╯"}
	if got, want := geminiCommandBlock(rows, 0, 4), "averylongcommandX continuation\ngit pull"; got != want {
		t.Fatalf("wrapped command block=%q, want %q", got, want)
	}
}

func TestGeminiCommandBlockPreservesHeredocAndCommitMessageFormatting(t *testing.T) {
	fixtures := []struct {
		name string
		rows []string
		want string
	}{
		{
			name: "heredoc Markdown",
			rows: []string{"cat <<'EOF'", "# Release notes", "", "Paragraph text", "", "- first item", "- second item", "", "  - nested item", "EOF"},
			want: "cat <<'EOF'\n# Release notes\n\nParagraph text\n\n- first item\n- second item\n\n  - nested item\nEOF",
		},
		{
			name: "commit subject and body",
			rows: []string{`git commit -m "feat: preserve blank lines`, "", `Body text"`},
			want: "git commit -m \"feat: preserve blank lines\n\nBody text\"",
		},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			screen := geminiMenuForCommandLines(fixture.rows)
			first, ok := parseScreen("gemini", screen)
			second, secondOK := parseScreen("gemini", "different scrollback\n"+screen)
			if !ok || !secondOK {
				t.Fatal("fixture Gemini menu did not parse")
			}
			if first.Command != fixture.want {
				t.Fatalf("command=%q, want %q", first.Command, fixture.want)
			}
			if promptID(first) != promptID(second) {
				t.Fatalf("prompt ID changed across reads: %s != %s", promptID(first), promptID(second))
			}
		})
	}
}

func geminiMenuForCommandLines(commandLines []string) string {
	const width = 84
	const innerWidth = width - 4
	outerRow := func(content string) string {
		padding := width - 4 - utf8.RuneCountInString(content)
		if padding < 0 {
			padding = 0
		}
		return "│ " + content + strings.Repeat(" ", padding) + " │"
	}
	innerBorder := func(left, right string) string {
		return outerRow(left + strings.Repeat("─", innerWidth-2) + right)
	}
	rows := []string{"╭" + strings.Repeat("─", width-2) + "╮", outerRow("? Shell  synthetic fixture command"), innerBorder("╭", "╮")}
	for _, line := range commandLines {
		content := "│ " + line
		padding := innerWidth - 2 - utf8.RuneCountInString(" "+line)
		if padding < 0 {
			padding = 0
		}
		rows = append(rows, outerRow(content+strings.Repeat(" ", padding)+"│"))
	}
	rows = append(rows, innerBorder("╰", "╯"), outerRow("Allow execution of [Shell]?"), outerRow("● 1. Allow once"), outerRow("  2. No, suggest changes (esc)"), "╰"+strings.Repeat("─", width-2)+"╯")
	return strings.Join(rows, "\n")
}

func TestEmitWaitGeminiCarriesCommandInJSON(t *testing.T) {
	for _, tc := range []struct {
		name, screen, command string
	}{
		{name: "multiple commands", screen: "history A\n" + geminiPermissionThreeOptions, command: "export GIT_SSH_COMMAND=ssh\ngit checkout main\ngit pull --ff-only"},
		{name: "warning and one command", screen: "history B\n" + geminiPermissionWarningTwoOptions, command: "cp /home/user/project/examples/release.yml .github/workflows/release.yml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := fakeScreenCLI(t, tc.screen)
			var got WaitResult
			err := emitWait(func(r WaitResult) error { got = r; return nil }, context.Background(), "pn_11111111-1111-1111-1111-111111111111", targetPane{Agent: "Gemini", Token: "token"}, "waiting", 5, cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111")
			if err != nil {
				t.Fatal(err)
			}
			if got.Command != tc.command || got.PromptID == "" || len(got.Options) == 0 {
				t.Fatalf("Gemini wait result = %#v", got)
			}
			encoded, err := json.Marshal(got)
			if err != nil || !strings.Contains(string(encoded), `"command":`) {
				t.Fatalf("waiting JSON omitted command: %s (err=%v)", encoded, err)
			}
		})
	}
}

func TestEmitWaitGeminiPromptIDDoesNotDependOnTailOrHistory(t *testing.T) {
	var ids []string
	for _, tc := range []struct {
		history string
		tail    int
	}{{"old history A", 5}, {"different history B\nmore old rows", 40}} {
		cli := fakeScreenCLI(t, tc.history+"\n"+geminiPermissionThreeOptions)
		err := emitWait(func(r WaitResult) error {
			ids = append(ids, r.PromptID)
			return nil
		}, context.Background(), "pn_11111111-1111-1111-1111-111111111111", targetPane{Agent: "Gemini", Token: "token"}, "waiting", tc.tail, cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111")
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(ids) != 2 || ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("prompt IDs changed with tail/history: %v", ids)
	}
}

func TestRunAnswerNavigatesGeminiMenuWithKeysAndVerifiesChange(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	state := filepath.Join(tmp, "state")
	log := filepath.Join(tmp, "keys")
	if err := os.WriteFile(state, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	firstScreen := filepath.Join(tmp, "first-screen")
	secondScreen := filepath.Join(tmp, "second-screen")
	doneScreen := filepath.Join(tmp, "done-screen")
	second := strings.Replace(geminiPermissionThreeOptions, "● 1. Allow once", "  1. Allow once", 1)
	second = strings.Replace(second, "  2. Allow for this session", "● 2. Allow for this session", 1)
	for path, data := range map[string]string{
		firstScreen:  geminiPermissionThreeOptions,
		secondScreen: second,
		doneScreen:   "✓ Shell permission accepted",
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Gemini","agentStatus":"needs-input"}]\n' ;;
  "pane read") case "$(cat %q)" in first) cat %q ;; second) cat %q ;; done) cat %q ;; esac ;;
  "pane send-key") case "$*" in *" Down") echo Down >> %q; printf second > %q ;; *" Enter") echo Enter >> %q; printf done > %q ;; esac ;;
  *) exit 0 ;;
esac
`, state, firstScreen, secondScreen, doneScreen, log, state, log, state)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	initial, _ := parseScreen("gemini", geminiPermissionThreeOptions)
	got, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "gemini", promptID(initial), 2, "", true, true)
	if err != nil || got.Status != "answered" {
		t.Fatalf("RunAnswer=%#v err=%v", got, err)
	}
	keys, err := os.ReadFile(log)
	if err != nil || string(keys) != "Down\nEnter\n" {
		t.Fatalf("Gemini keys=%q err=%v, want Down then Enter and no digits", keys, err)
	}
}

func fakeScreenCLI(t *testing.T, screen string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zentty")
	screenPath := filepath.Join(filepath.Dir(path), "screen")
	if err := os.WriteFile(screenPath, []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pane read") cat %q ;;
  *) exit 0 ;;
esac
`, screenPath)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeTargetScreenCLI(t *testing.T, screen, agent, status string) string {
	t.Helper()
	tmp := t.TempDir()
	path := filepath.Join(tmp, "zentty")
	screenPath := filepath.Join(tmp, "screen")
	if err := os.WriteFile(screenPath, []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"%%s","agentStatus":"%%s"}]\n' %q %q ;;
  "pane read") cat %q ;;
  *) exit 0 ;;
esac
`, agent, status, screenPath)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFilterPaneEventsDropsOtherPanes(t *testing.T) {
	raw := `{"type":"agent.phase","ts":"a","paneId":"pn_11111111-1111-1111-1111-111111111111","phase":"running"}` + "\n" +
		`{"type":"agent.phase","ts":"b","paneId":"pn_22222222-2222-2222-2222-222222222222","phase":"idle"}`
	got := filterPaneEvents(raw, "pn_11111111-1111-1111-1111-111111111111")
	if len(got) != 1 || got[0].TS != "a" {
		t.Fatalf("filtered events = %#v", got)
	}
}

func TestFilterPaneEventsFindsNestedAndSnakeCasePaneIDs(t *testing.T) {
	raw := `{"type":"agent.phase","context":{"pane_id":"pn_11111111-1111-1111-1111-111111111111"},"phase":"running"}` + "\n" +
		`{"type":"agent.phase","context":{"pane_id":"pn_22222222-2222-2222-2222-222222222222"},"phase":"idle"}`
	got := filterPaneEvents(raw, "pn_11111111-1111-1111-1111-111111111111")
	if len(got) != 1 || got[0].Phase != "running" {
		t.Fatalf("nested filtered events = %#v", got)
	}
}

func TestParseCodexPermissionAndClaudeOther(t *testing.T) {
	codex := `Would you like to run the following command?
Environment: local
Reason: check the shell
$ echo hi
› 1. Yes, proceed (y)
2. Yes, and don't ask again for commands that start with echo (p)
3. No, and tell Codex what to do differently (esc)
Press enter to confirm or esc to cancel`
	p, ok := parseScreen("codex", codex)
	if !ok || len(p.Options) != 3 || !p.Options[2].Text || p.Selected != 0 || !strings.Contains(p.Question, "Reason: check the shell") || !strings.Contains(p.Question, "echo hi") {
		t.Fatalf("Codex prompt = %#v, %v", p, ok)
	}
	if p.Command != "echo hi" {
		t.Fatalf("Codex command = %q, want echo hi", p.Command)
	}
	claude := "Use AskUserQuestion to ask this\nAsk · Color\n\nWhat color?\n❯ 1. Red\n     Choose red\n  2. Blue\n     Choose blue\n  3. Green\n     Choose green\n  4. Other\n     Type a different color\n  5. Type something else"
	p, ok = parseScreen("claude", claude)
	if !ok || len(p.Options) != 5 || !p.Options[3].Text || !p.Options[4].Text || p.Question != "What color?" || p.Selected != 0 {
		t.Fatalf("Claude prompt = %#v, %v", p, ok)
	}
	if promptID(p) == "" {
		t.Fatal("missing prompt id")
	}
}

func TestCodexWrappedApprovalWaitAndAnswerOptionThree(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	data, err := os.ReadFile(filepath.Join("..", "control", "testdata", "codex-permission-wrapped-option.txt"))
	if err != nil {
		t.Fatal(err)
	}
	screen := string(data)
	selectedTwo := strings.Replace(screen, "› 1. Yes, proceed", "  1. Yes, proceed", 1)
	selectedTwo = strings.Replace(selectedTwo, "  2. Yes, and don't ask again", "› 2. Yes, and don't ask again", 1)
	selectedThree := strings.Replace(selectedTwo, "  3. No, and tell Codex", "› 3. No, and tell Codex", 1)
	tmp := t.TempDir()
	cli := filepath.Join(tmp, "zentty")
	statusPath := filepath.Join(tmp, "status")
	countPath := filepath.Join(tmp, "down-count")
	keysPath := filepath.Join(tmp, "keys")
	acceptedPath := filepath.Join(tmp, "accepted")
	for path, content := range map[string]string{
		statusPath: "needs-input", filepath.Join(tmp, "screen-0"): screen,
		filepath.Join(tmp, "screen-1"): selectedTwo, filepath.Join(tmp, "screen-2"): selectedThree,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111"}]\n' ;;
  "pane read")
    if [ "$(cat %q)" = running ]; then printf 'Working (1s • esc to interrupt)\n› Ask Codex to do anything\n  GPT-5.6 · directory\n'; elif [ -f %q ]; then printf '›\n  GPT-5.6 · directory\n'; else
      n=0; [ -f %q ] && n=$(cat %q)
      case "$n" in 0) cat %q ;; 1) cat %q ;; *) cat %q ;; esac
    fi ;;
  "pane send-key")
    printf '%%s\n' "$*" >> %q
    case "$*" in *" Down") n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q ;; *" Enter") [ "$(cat %q)" = needs-input ] && touch %q || : ;; esac ;;
  "pane send") printf '%%s\n' "$*" >> %q; printf running > %q ;;
  *) exit 0 ;;
esac
`, statusPath, statusPath, acceptedPath, countPath, countPath, filepath.Join(tmp, "screen-0"), filepath.Join(tmp, "screen-1"), filepath.Join(tmp, "screen-2"), keysPath, countPath, countPath, countPath, statusPath, acceptedPath, keysPath, statusPath)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var waited WaitResult
	if err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, time.Second, func(result WaitResult) error {
		waited = result
		return nil
	}); err != nil {
		t.Fatalf("RunWait err=%v", err)
	}
	if waited.Event != "waiting" || len(waited.Options) != 3 || waited.Options[1].Label != "Yes, and don't ask again for commands that start with npm exec -- some-tool --workspace /tmp/demo --allow-read /tmp/demo/files (p)" || !waited.Options[2].Text {
		t.Fatalf("wait result = %#v", waited)
	}
	answerText := "Please adjust this command before proceeding."
	answered, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", waited.PromptID, 3, answerText, true, true)
	if err != nil || answered.Status != "answered" {
		t.Fatalf("answer result=%#v err=%v", answered, err)
	}
	calls, err := os.ReadFile(keysPath)
	if err != nil || strings.Count(string(calls), " Down\n") != 2 || strings.Count(string(calls), " Enter\n") != 2 || !strings.Contains(string(calls), "-- "+answerText) {
		t.Fatalf("answer calls=%q err=%v", calls, err)
	}
}

func TestParseCodexFolderAccessTrustScreen(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "codex-folder-access.txt"))
	if err != nil {
		t.Fatal(err)
	}
	screen := string(data)
	if !strings.Contains(screen, "/tmp/trust demo/work") || !strings.Contains(screen, "work"+strings.Repeat(" ", 8)) {
		t.Fatalf("fixture must contain a fake path and right padding")
	}
	prompt, ok := parseScreen("codex", screen)
	if !ok || len(prompt.Options) != 2 || prompt.Selected != 0 || prompt.Options[0].N != 1 || prompt.Options[1].N != 2 || prompt.Question == "" || promptID(prompt) == "" {
		t.Fatalf("Codex folder trust prompt = %#v, ok=%t", prompt, ok)
	}
	if prompt.Options[0].Label != "Trust and continue" || prompt.Options[1].Label != "Back to Agent Command Center" {
		t.Fatalf("trust options = %#v", prompt.Options)
	}
	if got := dismissalOption(prompt.Options); got != 0 {
		t.Fatalf("dismissal option = %d, want no option for Codex trust screen", got)
	}
	otherPath := strings.Replace(screen, "/tmp/trust demo/work", "/tmp/other/work", 1)
	other, ok := parseScreen("codex", otherPath)
	if !ok || promptID(other) == promptID(prompt) {
		t.Fatalf("trust prompt id did not include folder path: first=%q second=%q ok=%t", promptID(prompt), promptID(other), ok)
	}
}

func TestReadScreenFallsBackWhenScrollbackIsBlank(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "codex-folder-access.txt"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(t.TempDir(), "screen")
	log := filepath.Join(t.TempDir(), "reads")
	cli := filepath.Join(t.TempDir(), "zentty")
	if err := os.WriteFile(fixture, data, 0600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *--scrollback*) printf ' \n\n   \n' ;;
  *) cat %q ;;
esac
`, log, fixture)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := readScreen(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, "token", 40)
	if err != nil || !strings.Contains(got, "Folder access") || !strings.Contains(got, "Trust and continue") {
		t.Fatalf("fallback screen=%q err=%v", got, err)
	}
	reads, err := os.ReadFile(log)
	if err != nil || strings.Count(string(reads), "pane read") != 2 || !strings.Contains(string(reads), "--scrollback") {
		t.Fatalf("pane reads=%q err=%v, want scrollback then current screen", reads, err)
	}
}

func TestReadScreenKeepsNonblankScrollbackWithoutFallback(t *testing.T) {
	log := filepath.Join(t.TempDir(), "reads")
	cli := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
printf 'ordinary screen\n'
`, log)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := readScreen(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, "token", 40)
	reads, readErr := os.ReadFile(log)
	if err != nil || readErr != nil || got != "ordinary screen" || strings.Count(string(reads), "pane read") != 1 {
		t.Fatalf("screen=%q err=%v reads=%q readErr=%v", got, err, reads, readErr)
	}
}

func TestCodexFolderTrustWaitAndAnswer(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	data, err := os.ReadFile(filepath.Join("testdata", "codex-folder-access.txt"))
	if err != nil {
		t.Fatal(err)
	}
	screen := string(data)
	cli := fakeTargetScreenCLI(t, screen, "Codex", "needs-input")
	var waited WaitResult
	if err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, time.Second, func(result WaitResult) error {
		waited = result
		return nil
	}); err != nil {
		t.Fatalf("RunWait err=%v", err)
	}
	if waited.Event != "waiting" || waited.PromptID == "" || len(waited.Options) != 2 || waited.Options[0].Label != "Trust and continue" || waited.Options[1].Label != "Back to Agent Command Center" || !strings.Contains(waited.Question, "Continue only if you trust these files") {
		t.Fatalf("wait result = %#v", waited)
	}

	tmp := t.TempDir()
	initial := filepath.Join(tmp, "initial")
	selected := filepath.Join(tmp, "selected")
	done := filepath.Join(tmp, "done")
	keyLog := filepath.Join(tmp, "keys")
	selectedScreen := strings.Replace(screen, "› 1. Trust and continue", "  1. Trust and continue", 1)
	selectedScreen = strings.Replace(selectedScreen, "  2. Back to Agent Command Center", "› 2. Back to Agent Command Center", 1)
	for path, content := range map[string]string{initial: screen, selected: selectedScreen} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	answerCLI := filepath.Join(tmp, "zentty-answer")
	row := `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"needs-input"}`
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[%%s]\n' %q ;;
  "pane read") if [ -f %q ]; then printf 'Codex composer is ready\n'; elif [ -f %q ]; then cat %q; elif [ -f %q ]; then cat %q; else cat %q; fi ;;
  "pane send-key") case "$*" in *" Down") touch %q; printf 'Down\n' >> %q ;; *" Enter") touch %q; printf 'Enter\n' >> %q ;; esac ;;
  *) exit 0 ;;
esac
`, row, done, done, selected, selected, initial, initial, selected, keyLog, done, keyLog)
	if err := os.WriteFile(answerCLI, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	answered, err := RunAnswer(context.Background(), answerCLI, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", waited.PromptID, 1, "", true, true)
	if err != nil || answered.Status != "answered" || answered.PromptID != waited.PromptID {
		t.Fatalf("RunAnswer result=%#v err=%v", answered, err)
	}
	keys, err := os.ReadFile(keyLog)
	if err != nil || string(keys) != "Enter\n" {
		t.Fatalf("answer keys=%q err=%v, want Enter and verified screen dismissal", keys, err)
	}
}

func TestCodexLockWaitAnswerKeysAndTextRejection(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	lockBytes, err := os.ReadFile(filepath.Join("..", "control", "testdata", "codex-session-locked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lockScreen := string(lockBytes)
	prompt, ok := parseScreen("codex", lockScreen)
	if !ok || len(prompt.Options) != 3 || prompt.Question != "This conversation is open in another app\nClose it there and press R to continue here." {
		t.Fatalf("lock prompt=%+v active=%t", prompt, ok)
	}
	oldTimeout := codexPromptAnswerTimeout
	codexPromptAnswerTimeout = 30 * time.Millisecond
	t.Cleanup(func() { codexPromptAnswerTimeout = oldTimeout })
	for number, key := range map[int]string{1: "r", 2: "f", 3: "q"} {
		t.Run(key, func(t *testing.T) {
			tmp := t.TempDir()
			statePath, keyPath, screenPath := filepath.Join(tmp, "state"), filepath.Join(tmp, "keys"), filepath.Join(tmp, "screen")
			cli := filepath.Join(tmp, "zentty")
			t.Setenv("AGENT_OFFICE_HOME", tmp)
			_ = os.WriteFile(statePath, []byte("lock"), 0o600)
			if err := os.WriteFile(screenPath, []byte(lockScreen), 0o600); err != nil {
				t.Fatal(err)
			}
			row := `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"needs-input"}`
			script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[%%s]\n' %q ;;
  "pane read") if [ "$(cat %q)" = lock ]; then cat %q; else printf '› Ask Codex to do anything\n'; fi ;;
			  "pane send-key") last=; for arg do last=$arg; done; printf '%%s\n' "$last" >> %q; printf changed > %q ;;
  *) exit 0 ;;
esac
`, row, statePath, screenPath, keyPath, statePath)
			if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			got, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", promptID(prompt), number, "", true, true)
			if err != nil || got.Status != "answered" {
				t.Fatalf("RunAnswer=%+v err=%v controlLog=%+v", got, err, readControlLogEntries(t, tmp))
			}
			keys, err := os.ReadFile(keyPath)
			if err != nil || string(keys) != key+"\n" {
				t.Fatalf("sent keys=%q err=%v", keys, err)
			}
		})
	}
	t.Run("text rejected", func(t *testing.T) {
		cli := fakeTargetScreenCLI(t, lockScreen, "Codex", "needs-input")
		_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", "", 0, "hello", false, false)
		if err == nil || err.Error() != "session-open-elsewhere" {
			t.Fatalf("RunAnswer err=%v, want session-open-elsewhere", err)
		}
	})
}

func TestCodexAnswerVerifiesPromptAndRetriesEnterOnce(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	previousTimeout := codexPromptAnswerTimeout
	codexPromptAnswerTimeout = 30 * time.Millisecond
	t.Cleanup(func() { codexPromptAnswerTimeout = previousTimeout })
	data, err := os.ReadFile(filepath.Join("..", "control", "testdata", "codex-permission-wrapped-option.txt"))
	if err != nil {
		t.Fatal(err)
	}
	initial := string(data)
	moved := strings.Replace(initial, "› 1. Yes, proceed", "  1. Yes, proceed", 1)
	moved = strings.Replace(moved, "  2. Yes, and don't ask again", "› 2. Yes, and don't ask again", 1)
	selectedThird := strings.Replace(initial, "› 1. Yes, proceed", "  1. Yes, proceed", 1)
	selectedThird = strings.Replace(selectedThird, "  3. No, and tell Codex", "› 3. No, and tell Codex", 1)
	changed := strings.Replace(initial, "Reason: run a long command", "Reason: the request changed", 1)
	for _, tc := range []struct {
		name       string
		behavior   string
		option     int
		text       string
		wantEnters int
		wantErr    string
	}{
		{name: "first Enter lost then retry succeeds", behavior: "first-lost", option: 3, text: "Please adjust this command.", wantEnters: 2},
		{name: "both Enter presses lost", behavior: "both-lost", option: 1, wantEnters: 2, wantErr: "prompt-not-answered"},
		{name: "different prompt after first Enter", behavior: "changed", option: 1, wantEnters: 1},
		{name: "selection moved after first Enter", behavior: "moved", option: 1, wantEnters: 1, wantErr: "prompt-not-answered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			statePath := filepath.Join(tmp, "state")
			enterCountPath := filepath.Join(tmp, "enter-count")
			enterLogPath := filepath.Join(tmp, "enter-log")
			initialPath := filepath.Join(tmp, "initial")
			selectedPath := filepath.Join(tmp, "selected")
			changedPath := filepath.Join(tmp, "changed")
			movedPath := filepath.Join(tmp, "moved")
			textLogPath := filepath.Join(tmp, "text-log")
			cli := filepath.Join(tmp, "zentty")
			for path, content := range map[string]string{
				statePath: "initial", initialPath: initial, selectedPath: selectedThird, changedPath: changed, movedPath: moved,
			} {
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") status=needs-input; [ "$(cat %q)" = running ] && status=running; printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"%%s"}]\n' "$status" ;;
  "pane read") case "$(cat %q)" in initial) cat %q ;; selected) cat %q ;; changed) cat %q ;; moved) cat %q ;; done) printf '› Ask Codex to do anything\n' ;; esac ;;
  "pane send-key") case "$*" in *" Down") printf selected > %q ;; *" Enter")
    if [ "$(cat %q)" = text-sent ]; then printf running > %q; exit 0; fi
    printf 'Enter\n' >> %q
    n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q
    case "%s:$n" in first-lost:2) printf done > %q ;; changed:1) printf changed > %q ;; moved:1) printf moved > %q ;; esac
    ;; esac ;;
  "pane send") printf 'text sent\n' >> %q; printf text-sent > %q ;;
  *) exit 0 ;;
esac
`, statePath, statePath, initialPath, selectedPath, changedPath, movedPath, statePath, statePath, statePath, enterLogPath, enterCountPath, enterCountPath, enterCountPath, tc.behavior, statePath, statePath, statePath, textLogPath, statePath)
			if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			prompt, ok := parseScreen("codex", initial)
			if !ok || prompt.Selected != 0 {
				t.Fatalf("initial Codex prompt=%+v active=%t", prompt, ok)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			got, err := RunAnswer(ctx, cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", promptID(prompt), tc.option, tc.text, true, true)
			if tc.wantErr == "" {
				if err != nil || got.Status != "answered" {
					t.Fatalf("RunAnswer=%+v err=%v, want answered", got, err)
				}
			} else if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("RunAnswer err=%v, want %s", err, tc.wantErr)
			}
			log, err := os.ReadFile(enterLogPath)
			if err != nil || strings.Count(string(log), "Enter\n") != tc.wantEnters {
				t.Fatalf("Enter log=%q err=%v, want %d Enter presses", log, err, tc.wantEnters)
			}
			textLog, err := os.ReadFile(textLogPath)
			if tc.wantErr == "" && tc.text != "" && (err != nil || !strings.Contains(string(textLog), "text sent")) {
				t.Fatalf("text was not sent after verified prompt dismissal: log=%q err=%v", textLog, err)
			}
			if tc.wantErr != "" {
				if _, err := os.Stat(textLogPath); !os.IsNotExist(err) {
					t.Fatalf("text sent without verified dismissal: stat err=%v", err)
				}
			}
		})
	}
}

func TestClaudePermissionScreensWaitHiredAndAnswer(t *testing.T) {
	const readScreen = `Read file
Read(/tmp/outside/brief.md)
Do you want to proceed?
❯ 1. Yes
  2. Yes, allow reading from /tmp/outside during this session
  3. No
tab to amend · ctrl+x r to report unwanted prompt · esc to cancel`
	const bashScreen = `Bash command
Run shell command
npm ci 2>&1 | tail -5
Do you want to proceed?
❯ 1. Yes
  2. Yes, and don't ask again for: npm ci *
  3. Yes, and switch to auto mode · auto mode handles these prompts for you
  4. No
tab to amend · ctrl+x r to report unwanted prompt · esc to cancel`
	for _, tc := range []struct {
		name, screen, screenFile, command string
		options                           int
	}{
		{name: "read file", screen: readScreen, command: "Read(/tmp/outside/brief.md)", options: 3},
		{name: "bash command", screen: bashScreen, command: "npm ci 2>&1 | tail -5", options: 4},
		{name: "read file with separators", screenFile: "claude-read-permission-prompt.txt", command: "Read(/tmp/brief.md)", options: 3},
		{name: "bash command with separators", screenFile: "claude-bash-permission-prompt.txt", command: "npm --version", options: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			screen := tc.screen
			if tc.screenFile != "" {
				data, err := os.ReadFile(filepath.Join("testdata", tc.screenFile))
				if err != nil {
					t.Fatal(err)
				}
				screen = string(data)
			}
			t.Setenv("ZENTTY_PANE_ID", "")
			t.Setenv("AGENT_OFFICE_HIRED", "")
			cli := fakeTargetScreenCLI(t, screen, "Claude Code", "needs-input")
			var waited WaitResult
			if err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, time.Second, func(result WaitResult) error {
				waited = result
				return nil
			}); err != nil {
				t.Fatalf("RunWait err=%v", err)
			}
			if waited.Event != "waiting" || waited.Command != tc.command || !strings.Contains(waited.Question, tc.command) || len(waited.Options) != tc.options || waited.PromptID == "" {
				t.Fatalf("wait result=%+v, want waiting command %q with %d options", waited, tc.command, tc.options)
			}
			if strings.ContainsAny(waited.Question, "╌─━═") || strings.ContainsAny(waited.Command, "╌─━═") {
				t.Fatalf("separator leaked into prompt: %+v", waited)
			}

			home := t.TempDir()
			transcriptPath := filepath.Join(home, "active-session.jsonl")
			if err := os.WriteFile(transcriptPath, []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"running"}]}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			hired := targetPane{Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true, Status: "needs-input", RawAgentStatus: "needs-input", TranscriptPath: transcriptPath, TranscriptRoot: home}
			if got := resolveHiredAgentState(&hired, screen); got != "needs-input" || hired.StateSource != "screen" {
				t.Fatalf("hired state=%q source=%q, want needs-input from screen", got, hired.StateSource)
			}

			statePath := filepath.Join(t.TempDir(), "state")
			callsPath := filepath.Join(filepath.Dir(statePath), "calls")
			keysPath := filepath.Join(filepath.Dir(statePath), "keys")
			initialPath := filepath.Join(filepath.Dir(statePath), "initial-screen")
			selectedPath := filepath.Join(filepath.Dir(statePath), "selected-screen")
			readSelected := strings.Replace(screen, "❯ 1. Yes", "  1. Yes", 1)
			readSelected = strings.Replace(readSelected, "  2. ", "❯ 2. ", 1)
			if err := os.WriteFile(initialPath, []byte(screen), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(selectedPath, []byte(readSelected), 0o600); err != nil {
				t.Fatal(err)
			}
			cli = filepath.Join(filepath.Dir(statePath), "zentty")
			script := fmt.Sprintf(`#!/bin/sh
			printf '%%s\n' "$*" >> %q
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude Code","agentStatus":"needs-input"}]\n' ;;
  "pane read") case "$(cat %q)" in initial) cat %q ;; selected) cat %q ;; done) printf 'Permission request resolved\n' ;; esac ;;
  "pane send-key") case "$*" in *" Down") printf 'Down\n' >> %q; printf selected > %q ;; *" Enter") printf 'Enter\n' >> %q; printf done > %q ;; esac ;;
  *) exit 0 ;;
esac
			`, callsPath, statePath, initialPath, selectedPath, keysPath, statePath, keysPath, statePath)
			if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(statePath, []byte("initial"), 0o600); err != nil {
				t.Fatal(err)
			}
			answered, _, reason, err := runAnswerWithMeta(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "claude", waited.PromptID, 2, "", true, true, "answer", "")
			if err != nil || answered.Status != "answered" || answered.PromptID != waited.PromptID {
				calls, _ := os.ReadFile(keysPath)
				t.Fatalf("RunAnswer result=%+v reason=%s err=%v calls=%s", answered, reason, err, calls)
			}
			keys, err := os.ReadFile(keysPath)
			if err != nil || string(keys) != "Down\nEnter\n" {
				t.Fatalf("answer keys=%q err=%v, want Down then Enter", keys, err)
			}
		})
	}
}

func TestClaudeAnswerReportsPromptNotAnswered(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	screen, err := os.ReadFile(filepath.Join("testdata", "claude-bash-permission-prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	initial := string(screen)
	selected := strings.Replace(initial, "❯ 1. Yes", "  1. Yes", 1)
	selected = strings.Replace(selected, "  2. ", "❯ 2. ", 1)
	tmp := t.TempDir()
	statePath := filepath.Join(tmp, "state")
	initialPath := filepath.Join(tmp, "initial-screen")
	selectedPath := filepath.Join(tmp, "selected-screen")
	cli := filepath.Join(tmp, "zentty")
	for path, data := range map[string]string{initialPath: initial, selectedPath: selected, statePath: "initial"} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude Code","agentStatus":"needs-input"}]\n' ;;
  "pane read") case "$(cat %q)" in initial) cat %q ;; selected) cat %q ;; esac ;;
  "pane send-key") case "$*" in *" Down") printf selected > %q ;; esac ;;
  *) exit 0 ;;
esac
`, statePath, initialPath, selectedPath, statePath)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	prompt, ok := parseScreen("claude", initial)
	if !ok {
		t.Fatal("fixture did not parse as a Claude permission prompt")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_, err = RunAnswer(ctx, cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "claude", promptID(prompt), 2, "", true, true)
	if err == nil || err.Error() != "prompt-not-answered" {
		t.Fatalf("RunAnswer err=%v, want prompt-not-answered", err)
	}
}

func TestClaudeConversationPermissionTextIsNotPrompt(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	data, err := os.ReadFile(filepath.Join("testdata", "claude-false-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	screen := string(data)
	if prompt, ok := parseScreen("claude", screen); ok {
		t.Fatalf("conversation parsed as a prompt: %+v", prompt)
	}
	hired := targetPane{Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true, Status: "idle", RawAgentStatus: "idle"}
	if state := resolveHiredAgentState(&hired, screen); state != "idle" {
		t.Fatalf("hired state=%q, want idle", state)
	}

	cliDir := t.TempDir()
	statusPath := filepath.Join(cliDir, "status")
	screenPath := filepath.Join(cliDir, "screen")
	cli := filepath.Join(cliDir, "zentty")
	if err := os.WriteFile(statusPath, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(screenPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude Code","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "pane read") cat %q ;;
  "pane send") printf running > %q ;;
  *) exit 0 ;;
esac
`, statusPath, screenPath, statusPath)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var waited WaitResult
	if err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, time.Second, func(result WaitResult) error {
		waited = result
		return nil
	}); err != nil {
		t.Fatalf("RunWait err=%v", err)
	}
	if waited.Event != "idle" {
		t.Fatalf("RunWait event=%q, want idle", waited.Event)
	}
	answer, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "claude", "", 0, "/clear", false, false)
	if err != nil || answer.Status != "answered" {
		t.Fatalf("RunAnswer result=%+v err=%v, want text answer", answer, err)
	}
}

func TestDismissClaudeConversationPermissionTextDoesNotNeedMenuOption(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	data, err := os.ReadFile(filepath.Join("testdata", "claude-false-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	bootTime := time.Unix(1_700_000_000, 0).UTC()
	oldBootTime := systemBootTime
	systemBootTime = func() (time.Time, error) { return bootTime, nil }
	t.Cleanup(func() { systemBootTime = oldBootTime })
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	childDone := make(chan error, 1)
	go func() { childDone <- child.Wait() }()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		select {
		case <-childDone:
		case <-time.After(time.Second):
		}
	})

	home := t.TempDir()
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{
		Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: child.Process.Pid,
		BootTime: bootTime, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	statusPath := filepath.Join(tmp, "status")
	screenPath := filepath.Join(tmp, "screen")
	cli := filepath.Join(tmp, "zentty")
	if err := os.WriteFile(statusPath, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(screenPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Claude Code","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  "pane send") kill -TERM %d; printf exited > %q ;;
  *) exit 0 ;;
esac
`, testHiredPane, testHiredWL, strings.Repeat("a", 64), statusPath, testHiredPane, testHiredWL, screenPath, child.Process.Pid, statusPath)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RunDismiss(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, home); err != nil {
		t.Fatalf("RunDismiss err=%v, want dismiss without prompt-needs-option", err)
	}
}

func TestDismissCodexFolderTrustSendsCtrlC(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	fixture, err := os.ReadFile(filepath.Join("testdata", "codex-folder-access.txt"))
	if err != nil {
		t.Fatal(err)
	}
	bootTime := time.Unix(1_700_000_000, 0).UTC()
	oldBootTime := systemBootTime
	systemBootTime = func() (time.Time, error) { return bootTime, nil }
	t.Cleanup(func() { systemBootTime = oldBootTime })
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	childDone := make(chan error, 1)
	go func() { childDone <- child.Wait() }()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		select {
		case <-childDone:
		case <-time.After(time.Second):
		}
	})

	home := t.TempDir()
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{
		Agent: "codex", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: child.Process.Pid,
		BootTime: bootTime, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	cli := filepath.Join(tmp, "zentty")
	keys := filepath.Join(tmp, "keys")
	screen := filepath.Join(tmp, "screen")
	if err := os.WriteFile(screen, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Codex","agentStatus":"needs-input"}]\n' ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  "pane send-key") printf '%%s\n' "$*" >> %q; case "$*" in *" C-c") kill -TERM %d ;; esac ;;
  *) exit 0 ;;
esac
`, testHiredPane, testHiredWL, strings.Repeat("a", 64), testHiredPane, testHiredWL, screen, keys, child.Process.Pid)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RunDismiss(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, home); err != nil {
		t.Fatalf("RunDismiss err=%v", err)
	}
	data, err := os.ReadFile(keys)
	if err != nil || !strings.Contains(string(data), " C-c\n") || strings.Contains(string(data), " Enter") {
		t.Fatalf("dismiss keys=%q err=%v, want Ctrl+C and no Enter", data, err)
	}
}

func TestDismissCodexSessionLockSendsQ(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	fixture, err := os.ReadFile(filepath.Join("..", "control", "testdata", "codex-session-locked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	bootTime := time.Unix(1_700_000_000, 0).UTC()
	oldBootTime := systemBootTime
	systemBootTime = func() (time.Time, error) { return bootTime, nil }
	t.Cleanup(func() { systemBootTime = oldBootTime })
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	childDone := make(chan error, 1)
	go func() { childDone <- child.Wait() }()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		select {
		case <-childDone:
		case <-time.After(time.Second):
		}
	})
	home := t.TempDir()
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{Agent: "codex", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: child.Process.Pid, BootTime: bootTime, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	cli, screen, keys := filepath.Join(tmp, "zentty"), filepath.Join(tmp, "screen"), filepath.Join(tmp, "keys")
	if err := os.WriteFile(screen, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Codex","agentStatus":"needs-input"}]\n' ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  "pane send-key") printf '%%s\n' "$*" >> %q; case "$*" in *" q") kill -TERM %d ;; esac ;;
  *) exit 0 ;;
esac
`, testHiredPane, testHiredWL, strings.Repeat("a", 64), testHiredPane, testHiredWL, screen, keys, child.Process.Pid)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RunDismiss(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, home); err != nil {
		t.Fatalf("RunDismiss err=%v", err)
	}
	data, err := os.ReadFile(keys)
	if err != nil || !strings.Contains(string(data), " q\n") || strings.Contains(string(data), " Enter") {
		t.Fatalf("dismiss keys=%q err=%v, want q and no Enter", data, err)
	}
}

func TestParseCodexSendInputModalAndFallback(t *testing.T) {
	for _, file := range []string{"codex-send-input-selected-1.txt", "codex-send-input-selected-2.txt", "codex-send-input-long.txt"} {
		data, err := os.ReadFile(filepath.Join("../control/testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		p, ok := parseScreen("codex", string(data))
		wantSelected := 0
		if file == "codex-send-input-selected-2.txt" {
			wantSelected = 1
		}
		if !ok || len(p.Options) != 2 || p.Selected != wantSelected || !p.Options[1].Text || !strings.Contains(p.Question, "Input:") {
			t.Fatalf("%s prompt=%+v ok=%v", file, p, ok)
		}
	}
	for _, file := range []string{"codex-idle-brief-in-transcript.txt", "codex-idle-numbered-transcript.txt"} {
		data, err := os.ReadFile(filepath.Join("../control/testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := parseScreen("codex", string(data)); ok {
			t.Fatalf("%s incorrectly parsed as waiting", file)
		}
	}
	data, err := os.ReadFile(filepath.Join("../control/testdata", "codex-unknown-modal.txt"))
	if err != nil {
		t.Fatal(err)
	}
	p, ok := parseScreen("codex", string(data))
	if !ok || len(p.Options) != 2 || !strings.Contains(p.Question, "frobnicate") {
		t.Fatalf("unknown modal=%+v ok=%v", p, ok)
	}
	data, err = os.ReadFile(filepath.Join("../control/testdata", "codex-enter-to-confirm-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	p, ok = parseScreen("codex", string(data))
	if !ok || len(p.Options) != 2 || p.Question != "› Allow this action?" {
		t.Fatalf("known menu=%+v ok=%v", p, ok)
	}
}

func TestScreenTrimOnlyBlankEdges(t *testing.T) {
	got := trimBlankEdges("\n\nalpha\n\n beta \n\n")
	if got != "alpha\n\n beta " || strings.Contains(got, "\r") {
		t.Fatalf("trimmed screen = %q", got)
	}
}

func TestLastReplyNeverUsesScreenForTranscriptAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	screen := "auto · Gemini Hydrogen · medium\n← for agents · ? for shortcuts"
	for _, agent := range []string{"claude", "codex", "gemini", "agy"} {
		t.Run(agent, func(t *testing.T) {
			if got := lastReply(targetPane{Agent: agent, SessionID: "missing-session"}, screen); got != "" {
				t.Fatalf("lastReply = %q, want empty without transcript", got)
			}
		})
	}
}

func TestLastReplyReadsCodexRolloutWithSessionPrefix(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "rollout-test-01abc.jsonl")
	row := `{"timestamp":"2026-12-20T08:22:30Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Codex transcript answer"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lastReply(targetPane{Agent: "codex", SessionID: "codex:01abc"}, "← for agents · ? for shortcuts"); got != "Codex transcript answer" {
		t.Fatalf("lastReply = %q, want transcript answer", got)
	}
}

func TestResolvedClaudeMenuIsNotWaiting(t *testing.T) {
	screen := "Ask · Color\n\nWhat color?\n❯ 1. Red\n  2. Other\n\nAnswered Claude's questions:\n  What color? → Red\n\n⏺ received"
	if _, ok := parseScreen("claude", screen); ok {
		t.Fatal("resolved menu parsed as active")
	}
}

func TestClaudeTranscriptStateAndReplyUseBoundedTrustedPath(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "session.jsonl")
	content := `{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"A long answer"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	p := targetPane{Agent: "claude", TranscriptPath: path, TranscriptRoot: home}
	if !resolveClaudeState(&p, "plain screen") || p.StateSource != "transcript" {
		t.Fatal("expected completed Claude turn")
	}
	if got := lastReply(p, "screen fallback"); got != "A long answer" {
		t.Fatalf("lastReply = %q", got)
	}
	outside := targetPane{Agent: "claude", TranscriptPath: path, TranscriptRoot: t.TempDir()}
	if resolveClaudeState(&outside, "plain screen") || outside.StateSource == "transcript" {
		t.Fatal("transcript outside allowed root was trusted")
	}
}

func TestClaudeMenuOverridesIdleStatusAndCompletedTranscript(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "session.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"assistant","message":{"stop_reason":"end_turn"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := targetPane{Agent: "claude", Status: "idle", RawAgentStatus: "idle", TranscriptPath: path, TranscriptRoot: home}
	if resolveClaudeState(&p, "Ask · Color\n\nWhat color?\n❯ 1. Red\n  2. Blue") {
		t.Fatal("menu was resolved as idle")
	}
	if p.StateSource != "screen" {
		t.Fatalf("state source = %q, want screen", p.StateSource)
	}
}

func TestHiredResolverProcessScreenTranscriptZenttyPrecedence(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "session.jsonl")
	completed := `{"type":"assistant","timestamp":"2026-12-18T12:00:02Z","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(completed), 0600); err != nil {
		t.Fatal(err)
	}
	active := targetPane{ID: testHiredPane, Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true, Status: "running", RawAgentStatus: "running", TranscriptPath: path, TranscriptRoot: home, LastAnswerAt: time.Date(2026, 12, 18, 12, 0, 1, 0, time.UTC)}
	if got := resolveHiredAgentState(&active, "plain"); got != "idle" || active.StateSource != "transcript" {
		t.Fatalf("fresh end_turn state=%q source=%q", got, active.StateSource)
	}
	emptyStatus := targetPane{ID: testHiredPane, Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true, TranscriptPath: path, TranscriptRoot: home}
	if got := resolveHiredAgentState(&emptyStatus, "plain"); got != "idle" || emptyStatus.StateSource != "transcript" {
		t.Fatalf("empty Zentty status state=%q source=%q", got, emptyStatus.StateSource)
	}
	dead := targetPane{Agent: "claude", AgentPID: 1 << 30, HiredRecord: true, Status: "idle", RawAgentStatus: "idle", TranscriptPath: path, TranscriptRoot: home}
	if got := resolveHiredAgentState(&dead, "plain"); got != "exited" || dead.StateSource != "process" {
		t.Fatalf("dead process state=%q source=%q", got, dead.StateSource)
	}
	trust := "Quick safety check: Is this a project you created or one you trust?\n\n❯ No, exit\n  Yes, I trust this folder\n\nenter to confirm · esc to cancel"
	prompt, ok := parseScreen("claude", trust)
	if !ok || len(prompt.Options) != 2 || prompt.Selected != 0 {
		t.Fatalf("trust menu=%+v ok=%t", prompt, ok)
	}
}

func TestCodexWorkingScreenOverridesStaleNeedsInputButKeepsMenus(t *testing.T) {
	working := "╭─ Update available ─╮\n│ A new version is available │\n╰────────────────────╯\n" +
		"• Working (2m 40s · esc to interrupt)\n\n› Ask Codex to do anything\n›\n"
	p := targetPane{Agent: "codex", Status: "needs-input", RawAgentStatus: "needs-input"}
	if !resolveCodexRunningScreen(&p, working) || p.Status != "running" || p.StateSource != "screen" {
		t.Fatalf("working state=%q source=%q", p.Status, p.StateSource)
	}

	menuBytes, err := os.ReadFile(filepath.Join("..", "control", "testdata", "codex-permission-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	menu := targetPane{Agent: "codex", Status: "needs-input", RawAgentStatus: "needs-input"}
	if resolveCodexRunningScreen(&menu, string(menuBytes)) || menu.Status != "needs-input" {
		t.Fatalf("approval menu state=%q source=%q; menu must remain waiting", menu.Status, menu.StateSource)
	}

	unknown := targetPane{Agent: "codex", Status: "needs-input", RawAgentStatus: "needs-input"}
	if resolveCodexRunningScreen(&unknown, "Sign in to continue") || unknown.Status != "needs-input" {
		t.Fatalf("unknown screen state=%q; should remain waiting", unknown.Status)
	}
	quoted := targetPane{Agent: "codex", Status: "needs-input", RawAgentStatus: "needs-input"}
	if resolveCodexRunningScreen(&quoted, "Earlier message said ‘esc to interrupt’ without a timer.\n\n›") || quoted.Status != "needs-input" {
		t.Fatalf("quoted status text changed state to %q", quoted.Status)
	}
}

func TestHiredCodexRunningHookStatusOverridesEmptyComposer(t *testing.T) {
	screen := "  Worked for 2s • 21:54\n⚠ Heads up, you have less than 50% of your 5h limit left. Run /status for a breakdown.\n                         ⚠ 5h limit: 48% left · resets at 22:51 · /status\n› Ask Codex to do anything\n  GPT-6 Luna medium · /tmp/project · Check agent-office rehire\n  ← for agents · ? for shortcuts                                    ⚠ 4 warnings · f2 to view\n"
	p := targetPane{Agent: "codex", AgentPID: os.Getpid(), HiredRecord: true, Status: "running", RawAgentStatus: "running"}
	if got := resolveHiredAgentState(&p, screen); got != "running" || p.StateSource != "zentty" {
		t.Fatalf("hired Codex state=%q source=%q, want running from zentty", got, p.StateSource)
	}

	unknown := targetPane{Agent: "codex", AgentPID: os.Getpid(), HiredRecord: true, Status: "", RawAgentStatus: ""}
	if got := resolveHiredAgentState(&unknown, "Sign in to continue"); got != "" || unknown.StateSource != "zentty" {
		t.Fatalf("unknown Codex screen state=%q source=%q, want unresolved zentty state", got, unknown.StateSource)
	}
}

func TestHiredGeminiResolverUsesTranscriptBeforeZentty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := writeGeminiHireTranscript(t, home, `{"id":"g1","type":"gemini","content":"finished"}`+"\n")
	old := time.Now().Add(-5 * time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	p := targetPane{Agent: "gemini", AgentPID: os.Getpid(), HiredRecord: true, Status: "running", RawAgentStatus: "running", TranscriptPath: path}
	if got := resolveHiredAgentState(&p, "> Type your message"); got != "idle" || p.StateSource != "transcript" {
		t.Fatalf("state=%q source=%q", got, p.StateSource)
	}
}

func TestSameSecondTranscriptCompletionBeforeAnswerRemainsRunning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	answerAt := time.Now().UTC().Truncate(time.Second).Add(-8*time.Second + 700*time.Millisecond)
	turnAt := answerAt.Truncate(time.Second).Add(200 * time.Millisecond)
	for _, agent := range []string{"claude", "gemini"} {
		t.Run(agent, func(t *testing.T) {
			var path string
			if agent == "claude" {
				path = filepath.Join(home, "claude.jsonl")
				row := `{"type":"assistant","timestamp":"` + turnAt.Format(time.RFC3339Nano) + `","message":{"stop_reason":"end_turn"}}` + "\n"
				if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				path = writeGeminiHireTranscript(t, home, `{"id":"g1","type":"gemini","timestamp":"`+turnAt.Format(time.RFC3339Nano)+`","content":"old reply"}`+"\n")
			}
			fileUpdatedAfterAnswer := answerAt.Add(100 * time.Millisecond)
			if err := os.Chtimes(path, fileUpdatedAfterAnswer, fileUpdatedAfterAnswer); err != nil {
				t.Fatal(err)
			}
			p := targetPane{
				ID: testHiredPane, Agent: agent, AgentPID: os.Getpid(), HiredRecord: true,
				Status: "running", TranscriptPath: path, TranscriptRoot: home, LastAnswerAt: answerAt,
			}
			if got := resolveHiredAgentState(&p, "plain"); got != "running" || p.StateSource != "transcript" {
				t.Fatalf("state=%q source=%q, want running from the older transcript row", got, p.StateSource)
			}
		})
	}
}

func TestTranscriptTurnAt200msBeforeAnswerAt700msRemainsRunning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := time.Now().UTC().Truncate(time.Minute).Add(-time.Second * 20)
	turnAt := base.Add(10*time.Second + 200*time.Millisecond)
	answerAt := base.Add(10*time.Second + 700*time.Millisecond)
	claudePath := filepath.Join(home, "claude-precision.jsonl")
	claudeRow := `{"type":"assistant","timestamp":"` + turnAt.Format(time.RFC3339Nano) + `","message":{"stop_reason":"end_turn"}}` + "\n"
	if err := os.WriteFile(claudePath, []byte(claudeRow), 0o600); err != nil {
		t.Fatal(err)
	}
	claude := targetPane{
		ID: testHiredPane, Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true,
		TranscriptPath: claudePath, TranscriptRoot: home, LastAnswerAt: answerAt,
	}
	if got := resolveHiredAgentState(&claude, "plain"); got != "running" || claude.StateSource != "transcript" {
		t.Fatalf("Claude state=%q source=%q, want running", got, claude.StateSource)
	}

	geminiPath := writeGeminiHireTranscript(t, home, `{"id":"g1","type":"gemini","timestamp":"`+turnAt.Format(time.RFC3339Nano)+`","content":"old reply"}`+"\n")
	fileUpdatedLater := answerAt.Add(100 * time.Millisecond)
	if err := os.Chtimes(geminiPath, fileUpdatedLater, fileUpdatedLater); err != nil {
		t.Fatal(err)
	}
	gemini := targetPane{
		ID: testHiredPane, Agent: "gemini", AgentPID: os.Getpid(), HiredRecord: true,
		TranscriptPath: geminiPath, LastAnswerAt: answerAt,
	}
	if got := resolveHiredAgentState(&gemini, "plain"); got != "running" || gemini.StateSource != "transcript" {
		t.Fatalf("Gemini state=%q source=%q, want running", got, gemini.StateSource)
	}
}

func TestHiredAgyResolverUsesSessionTranscriptAndScreenMenu(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sessionID := "antigravity:synthetic-conversation"
	path := agyTranscriptPath(sessionID, home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"USER_INPUT","content":"task"}`+"\n"+`{"type":"PLANNER_RESPONSE","status":"DONE","content":"finished"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	p := targetPane{ID: testHiredPane, Agent: "Antigravity", SessionID: sessionID, AgentPID: os.Getpid(), HiredRecord: true, Status: "running", RawAgentStatus: "running"}
	if got := resolveHiredAgentState(&p, "plain"); got != "idle" || p.StateSource != "transcript" {
		t.Fatalf("state=%q source=%q, want idle from transcript", got, p.StateSource)
	}
	if got := lastReply(p, "plain"); got != "finished" {
		t.Fatalf("lastReply=%q, want transcript reply", got)
	}
	menu := "Tool\ntool:update_steps\n\nGrant requested permission?\n> 1. Yes, grant permission\n  2. No, deny permission\n\n↑/↓ Navigate · tab Amend\nesc to cancel"
	if got := resolveHiredAgentState(&p, menu); got != "needs-input" || p.StateSource != "screen" {
		t.Fatalf("menu state=%q source=%q, want needs-input from screen", got, p.StateSource)
	}
}

func TestRunAnswerPersistsLastAnswerAtForAgy(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	sessionID := "antigravity:synthetic-conversation"
	path := agyTranscriptPath(sessionID, home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"USER_INPUT","content":"old task"}`+"\n"+`{"type":"PLANNER_RESPONSE","status":"DONE","content":"old reply"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{
		Agent: "agy", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(),
		BootTime: boot, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	status := filepath.Join(dir, "status")
	calls := filepath.Join(dir, "calls")
	if err := os.WriteFile(status, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Antigravity","agentStatus":"%%s","sessionId":"%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") printf 'Antigravity ready\n' ;;
  "pane send") echo sent >> %q; printf running > %q ;;
  *) exit 0 ;;
esac
`, testHiredPane, testHiredWL, k6Token, sessionID, status, testHiredPane, testHiredWL, calls, status)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, "agy", "", 0, "continue", false, false, home); err != nil {
		t.Fatalf("RunAnswer: %v", err)
	}
	record := readHiredPaneForTest(t, home, testHiredPane)
	if record.LastAnswerAt.IsZero() {
		t.Fatalf("AGY LastAnswerAt was not persisted: %+v", record)
	}
}

func TestCodexTranscriptPathStripsSessionPrefixAndIgnoresOldCompletion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".codex", "sessions", "2026", "12", "18")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "rollout-test-01abc.jsonl")
	old := `{"type":"event_msg","timestamp":"2026-12-18T12:00:00Z","payload":{"type":"task_complete"}}` + "\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	found, roots := codexTranscriptPath("codex:01abc")
	if found != path {
		t.Fatalf("path=%q, want %q", found, path)
	}
	after := time.Date(2026, 12, 18, 12, 0, 1, 0, time.UTC)
	state, known := transcript.CodexTurnStateAfter(found, roots, after)
	if !known || state != "running" {
		t.Fatalf("old completion state=(%q,%t), want running", state, known)
	}
	newEvent := `{"type":"event_msg","timestamp":"2026-12-18T12:00:02Z","payload":{"type":"task_complete"}}` + "\n"
	if err := os.WriteFile(path, []byte(old+newEvent), 0600); err != nil {
		t.Fatal(err)
	}
	state, known = transcript.CodexTurnStateAfter(found, roots, after)
	if !known || state != "idle" {
		t.Fatalf("fresh completion state=(%q,%t), want idle", state, known)
	}
}

func TestInterruptTurnEndedUsesAgentCompletionSources(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex", "sessions")
	if err := os.MkdirAll(codexDir, 0700); err != nil {
		t.Fatal(err)
	}
	codexPath := filepath.Join(codexDir, "rollout-test.jsonl")
	if err := os.WriteFile(codexPath, []byte(`{"type":"event_msg","timestamp":"2026-12-18T12:00:02Z","payload":{"type":"turn_aborted"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	codex := targetPane{ID: testHiredPane, Agent: "codex", SessionID: "codex:test", CodexTranscriptPath: codexPath, LastAnswerAt: time.Date(2026, 12, 18, 12, 0, 1, 0, time.UTC)}
	if !interruptTurnEnded(&codex, "• Working (3s · esc to interrupt)\n›", home) {
		t.Fatal("Codex turn_aborted was not recognized")
	}
	claudePath := filepath.Join(home, "claude.jsonl")
	if err := os.WriteFile(claudePath, []byte(`{"type":"assistant","timestamp":"2026-12-18T12:00:02Z","message":{"stop_reason":"end_turn","content":[]}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	claude := targetPane{Agent: "claude", TranscriptPath: claudePath, TranscriptRoot: home}
	if !interruptTurnEnded(&claude, "plain", home) {
		t.Fatal("Claude end_turn was not recognized")
	}
	if !interruptTurnEnded(&claude, "[Request interrupted by user]", home) {
		t.Fatal("Claude interruption screen was not recognized")
	}
}

func TestRunAnswerUsesClaudeTranscriptWhenZenttyStatusIsMissing(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	for _, tc := range []struct{ name, stopReason, status, wantErr string }{
		{name: "completed transcript permits send with live Zentty idle status", stopReason: "end_turn", status: "idle"},
		{name: "unfinished transcript stays busy", stopReason: "tool_use", wantErr: "agent-busy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			transcriptPath := filepath.Join(home, "session.jsonl")
			transcriptLine := `{"type":"assistant","message":{"stop_reason":"` + tc.stopReason + `","content":[{"type":"text","text":"reply"}]}}` + "\n"
			if err := os.WriteFile(transcriptPath, []byte(transcriptLine), 0o600); err != nil {
				t.Fatal(err)
			}
			boot, err := systemBootTime()
			if err != nil {
				t.Fatal(err)
			}
			if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC(), TranscriptPath: transcriptPath}); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			cli := filepath.Join(dir, "zentty")
			state := filepath.Join(dir, "state")
			sent := filepath.Join(dir, "sent")
			if err := os.WriteFile(state, []byte(tc.status), 0o600); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") printf 'Claude ready\n' ;;
  "pane send") echo "$*" > %q; printf running > %q ;;
  *) exit 0 ;;
esac
`, testHiredPane, testHiredWL, strings.Repeat("a", 64), state, testHiredPane, testHiredWL, sent, state)
			if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			_, err = RunAnswer(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, "", "", 0, "hello", false, false, home)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("RunAnswer err=%v, want %s", err, tc.wantErr)
				}
				if _, statErr := os.Stat(sent); !os.IsNotExist(statErr) {
					t.Fatalf("unfinished turn sent text: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("RunAnswer err=%v", err)
			}
			data, err := os.ReadFile(sent)
			if err != nil {
				t.Fatal(err)
			}
			if tc.status == "idle" && strings.Contains(string(data), "pane send --force") {
				t.Fatalf("send unexpectedly forced with live Zentty status: %q", data)
			}
			updated := readHiredPaneForTest(t, home, testHiredPane)
			if updated.LastAnswerAt.IsZero() {
				t.Fatalf("LastAnswerAt not persisted for plain answer: %+v", updated)
			}
			entries := readControlLogEntries(t, home)
			if len(entries) == 0 || entries[len(entries)-1].StateSource != "transcript" {
				t.Fatalf("state source log = %#v", entries)
			}
		})
	}
}

func TestWaitAndAnswerRejectPaneWithoutAgentTool(t *testing.T) {
	p := targetPane{ID: "pn_11111111-1111-1111-1111-111111111111", Worklane: "wl_11111111-1111-1111-1111-111111111111", Token: "token", Status: "idle"}
	err := validateTargetPane(p, p.Worklane)
	if err == nil || err.Error() != "no-agent" {
		t.Fatalf("empty agentTool error=%v, want no-agent", err)
	}
}

func TestRunWaitWithoutHiredRecordKeepsNoAgentGracePeriod(t *testing.T) {
	oldGrace := noAgentGracePeriod
	noAgentGracePeriod = 100 * time.Millisecond
	t.Cleanup(func() { noAgentGracePeriod = oldGrace })
	cli := fakeWaitCLI(t, filepath.Join(t.TempDir(), "calls"), `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentStatus":"idle"}`)
	var events []string
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 2*time.Second, func(r WaitResult) error {
		events = append(events, r.Event)
		return ErrWaitContinue
	}, t.TempDir())
	if err == nil || err.Error() != "no-agent" {
		t.Fatalf("RunWait err=%v, want no-agent", err)
	}
	for _, event := range events {
		if event == "exited" {
			t.Fatalf("untracked pane was reported exited; events=%v", events)
		}
	}
}

func TestRunAnswerWithoutHiredRecordReturnsNoAgent(t *testing.T) {
	cli := fakeWaitCLI(t, filepath.Join(t.TempDir(), "calls"), `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentStatus":"idle"}`)
	_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "", "", 0, "hello", false, false, t.TempDir())
	if err == nil || err.Error() != "no-agent" {
		t.Fatalf("RunAnswer err=%v, want no-agent", err)
	}
}

func TestRunWaitWaitsForEventsWhenIdleIsExcluded(t *testing.T) {
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "list-count")
	cli := fakeWaitCLI(t, logPath, `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}`)
	// Keep the timing window generous under loaded CI; the call-count bound scales with it.
	ctx, cancel := context.WithTimeout(context.Background(), 10500*time.Millisecond)
	defer cancel()
	var timeoutSeen bool
	err := RunWait(ctx, cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 10500*time.Millisecond, func(r WaitResult) error {
		if r.Event == "timeout" {
			timeoutSeen = true
		}
		return ErrWaitContinue
	})
	if !errors.Is(err, context.DeadlineExceeded) || !timeoutSeen {
		t.Fatalf("RunWait err=%v timeout event=%t", err, timeoutSeen)
	}
	data, e := os.ReadFile(logPath)
	if e != nil {
		t.Fatal(e)
	}
	calls := strings.Count(string(data), "list\n")
	if calls > 20 {
		t.Fatalf("list calls in 10.5s=%d, want at most 20", calls)
	}
}

func TestRunWaitReturnsPaneExitedWhenExitedIsFilteredOut(t *testing.T) {
	cli := fakeWaitCLI(t, filepath.Join(t.TempDir(), "list-count"), `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"exited"}`)
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 10*time.Second, func(WaitResult) error { return ErrWaitContinue })
	if err == nil || err.Error() != "pane-exited" {
		t.Fatalf("RunWait err=%v, want pane-exited", err)
	}
}

func TestRunWaitRetriesTemporaryPaneReadFailure(t *testing.T) {
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	cli := filepath.Join(dir, "zentty")
	row := `[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"exited"}]`
	script := "#!/bin/sh\ncase \"$1 $2\" in\n  'list --include-control-token')\n    n=0; test -f " + count + " && n=$(cat " + count + "); n=$((n+1)); echo $n > " + count + "\n    if [ $n -eq 1 ]; then exit 1; fi\n    printf '%s\\n' '" + row + "' ;;\n  'list --json') printf '%s\\n' '[]' ;;\n  *) exit 0 ;;\nesac\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var event string
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 4*time.Second, func(r WaitResult) error { event = r.Event; return nil })
	if err != nil || event != "exited" {
		t.Fatalf("RunWait err=%v event=%q, want exited event", err, event)
	}
	if raw, err := os.ReadFile(count); err != nil || strings.TrimSpace(string(raw)) != "2" {
		t.Fatalf("list attempts=%q err=%v, want 2", raw, err)
	}
}

func TestRunWaitReturnsPaneUnavailableAfterRepeatedReadFailure(t *testing.T) {
	cli := filepath.Join(t.TempDir(), "zentty")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 250*time.Millisecond, func(WaitResult) error { return nil })
	if err == nil || err.Error() != "pane-unavailable" {
		t.Fatalf("RunWait err=%v, want pane-unavailable", err)
	}
}

func TestPaneResolutionDistinguishesIncompleteUnknownAndExited(t *testing.T) {
	defer zentty.SetPaneSource(nil)
	zentty.SetPaneSource(&zentty.PaneSource{Get: func(id string) (zentty.PaneRecord, bool, error) {
		if id == "known-session" {
			return zentty.PaneRecord{SessionID: id, Tool: "claude", PaneID: "pn_12345678-1234-1234-1234-123456789abc", Token: strings.Repeat("a", 64), Socket: "/tmp/zentty.sock", CLI: "/usr/bin/zentty"}, true, nil
		}
		return zentty.PaneRecord{}, false, nil
	}, List: func() ([]zentty.PaneRecord, error) { return nil, nil }})
	fullPane := testHiredPane
	shortPane := fullPane[:len("pn_")+8]
	local := `[{"id":"` + fullPane + `","worklaneID":"` + testHiredWL + `","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}]`
	cli := fakePaneResolutionCLI(t, local, "[]")
	var events []string
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, shortPane, 40, time.Second, func(result WaitResult) error {
		events = append(events, result.Event)
		return nil
	})
	if err == nil || err.Error() != "pane-id-incomplete" || len(events) != 0 {
		t.Fatalf("short pane wait err=%v events=%v, want pane-id-incomplete without events", err, events)
	}
	var paneErr *PaneResolutionError
	if !errors.As(err, &paneErr) || paneErr.FullPaneID != fullPane {
		t.Fatalf("short pane error=%#v, full id=%q", paneErr, fullPane)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, shortPane, "", "", 0, "hello", false, false); err == nil || err.Error() != "pane-id-incomplete" {
		t.Fatalf("short pane answer err=%v, want pane-id-incomplete", err)
	}

	unknown := "pn_99999999-9999-9999-9999-999999999999"
	unknownCLI := fakePaneResolutionCLI(t, "[]", "[]")
	events = nil
	err = RunWait(context.Background(), unknownCLI, "/tmp/zentty.sock", testHiredWL, unknown, 40, time.Second, func(result WaitResult) error {
		events = append(events, result.Event)
		return nil
	})
	if err == nil || err.Error() != "unknown-pane" || len(events) != 0 {
		t.Fatalf("unknown pane wait err=%v events=%v, want immediate unknown-pane", err, events)
	}
	if _, err := RunAnswer(context.Background(), unknownCLI, "/tmp/zentty.sock", testHiredWL, unknown, "", "", 0, "hello", false, false); err == nil || err.Error() != "unknown-pane" {
		t.Fatalf("unknown pane answer err=%v, want unknown-pane", err)
	}

	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := writeHiredPaneForTest(t, home, fullPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	events = nil
	err = RunWait(context.Background(), unknownCLI, "/tmp/zentty.sock", testHiredWL, fullPane, 40, time.Second, func(result WaitResult) error {
		events = append(events, result.Event)
		return ErrWaitContinue
	}, home)
	if err == nil || err.Error() != "pane-exited" || len(events) != 1 || events[0] != "exited" {
		t.Fatalf("known closed hired pane wait err=%v events=%v, want exited/pane-exited", err, events)
	}
}

func TestPaneResolutionReportsAmbiguousPrefix(t *testing.T) {
	local := `[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"` + testHiredWL + `"},{"id":"pn_11111111-2222-3333-4444-555555555555","worklaneID":"` + testHiredWL + `"}]`
	cli := fakePaneResolutionCLI(t, local, "[]")
	_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, "pn_11111111", "", "", 0, "hello", false, false)
	if err == nil || err.Error() != "ambiguous-pane" {
		t.Fatalf("ambiguous prefix answer err=%v, want ambiguous-pane", err)
	}
}

func TestAnswerAndInterruptReportUnknownPaneWithoutRegistration(t *testing.T) {
	const pane = "pn_77777777-7777-7777-7777-777777777777"
	rows := `[{"id":"` + pane + `","worklaneID":"` + testHiredWL + `","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]`
	cli := fakePaneResolutionCLI(t, rows, rows)
	home := t.TempDir()
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, pane, "", "", 0, "hello", false, false, home); err == nil || err.Error() != "unknown-pane" {
		t.Fatalf("unregistered answer error=%v, want unknown-pane", err)
	}
	if _, err := RunInterrupt(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, pane, time.Second, home); err == nil || err.Error() != "unknown-pane" {
		t.Fatalf("unregistered interrupt error=%v, want unknown-pane", err)
	}
}

func TestWaitDismissedTreatsMissingPaneAsDismissedWhileAgentAlive(t *testing.T) {
	cli := fakePaneResolutionCLI(t, "[]", "[]")
	if !waitDismissed(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, os.Getpid(), 300*time.Millisecond) {
		t.Fatal("waitDismissed = false for missing pane with live agent process, want true")
	}
}

func fakePaneResolutionCLI(t *testing.T, localRows, globalRows string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '%%s' %q ;;
  "list --json") printf '%%s' %q ;;
  *) exit 0 ;;
esac
`, localRows, globalRows)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunWaitWaitsForAgentRegistrationAfterHire(t *testing.T) {
	tmp := t.TempDir()
	count := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token")
    n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q
    if [ "$n" -lt 3 ]; then printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentStatus":"idle"}]\n'
    else printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]\n'; fi ;;
  "pane read") : ;;
  *) exit 0 ;;
esac
`, count, count, count)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var got WaitResult
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 10*time.Second, func(r WaitResult) error { got = r; return nil })
	if err != nil || got.Event != "idle" || got.Agent != "claude" {
		t.Fatalf("RunWait result=%#v err=%v", got, err)
	}
	n, _ := os.ReadFile(count)
	if strings.TrimSpace(string(n)) != "3" {
		t.Fatalf("agent registration polls=%q", n)
	}
}

func TestRunWaitEmitsAlreadyIdleImmediately(t *testing.T) {
	cli := fakeWaitCLI(t, filepath.Join(t.TempDir(), "calls"), `{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}`)
	var got WaitResult
	err := RunWait(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", 40, 10*time.Second, func(r WaitResult) error { got = r; return nil })
	if err != nil || got.Event != "idle" {
		t.Fatalf("RunWait result=%#v err=%v", got, err)
	}
}

func TestWaitForTurnStartRequiresRunningRatherThanScreenChange(t *testing.T) {
	tmp := t.TempDir()
	state := filepath.Join(tmp, "state")
	if err := os.WriteFile(state, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]\n' ;;
  "pane read") cat %q ;;
  *) exit 0 ;;
esac
`, state)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if waitForTurnStart(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "before", false, 200*time.Millisecond) {
		t.Fatal("unchanged screen started a turn")
	}
	if err := os.WriteFile(state, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	if waitForTurnStart(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "before", false, 200*time.Millisecond) {
		t.Fatal("screen change alone was treated as a started turn")
	}
}

func TestSendCodexTextRetriesEnterWithoutInterruptAndReturnsScreen(t *testing.T) {
	cli, log := fakeCodexSubmitCLI(t, false)
	err := sendCodexText(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "token", "long message", "composer", false, 10*time.Millisecond, 50*time.Millisecond)
	var screenErr *ScreenError
	if !errors.As(err, &screenErr) || screenErr.Error() != "agent-not-started" || screenErr.Screen != "composer" {
		t.Fatalf("sendCodexText error=%v, want agent-not-started", err)
	}
	data, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	want := "send\nEnter\nEnter\n"
	if string(data) != want {
		t.Fatalf("Codex send sequence=%q, want %q", data, want)
	}
	if strings.Contains(string(data), "C-c") {
		t.Fatalf("Codex answer sent C-c: %q", data)
	}
}

func TestSendCodexTextReportsOnlyRunningAsSuccess(t *testing.T) {
	cli, log := fakeCodexSubmitCLI(t, true)
	err := sendCodexText(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "token", "long message", "composer", false, 10*time.Millisecond, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("sendCodexText error=%v", err)
	}
	data, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(data) != "send\nEnter\nEnter\n" {
		t.Fatalf("Codex successful send sequence=%q", data)
	}
}

func TestCodexComposerNotEmpty(t *testing.T) {
	empty := "› Reply with exactly BLUE\n• BLUE\n  Worked for <1s\n› Ask Codex to do anything\n  GPT-5.6 model · directory\n  ← for agents"
	if codexComposerNotEmpty(empty) {
		t.Fatal("placeholder composer marked non-empty")
	}
	for _, screen := range []string{
		"› Reply with exactly BLUE\n• BLUE\n  Worked for <1s\n› unfinished text\n  GPT-5.6 model · directory",
		"› Reply with exactly BLUE\n• BLUE\n  Worked for <1s\n› Ask Codex to do anything\n  unfinished continuation\n  GPT-5.6 model · directory",
	} {
		if !codexComposerNotEmpty(screen) {
			t.Fatalf("non-empty composer not detected in %q", screen)
		}
	}
}

func TestRunAnswerRejectsNonEmptyCodexComposerBeforeSending(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	log := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	screen := "› previous question\n• previous answer\n  Worked for 1s\n› unsent draft\n  GPT-5.6 model · directory"
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}]\n' ;;
  "pane read") printf '%%b' %q ;;
  "pane send"|"pane send-key") echo called >> %q ;;
  *) exit 0 ;;
esac
`, screen, log)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", "", 0, "new answer", false, false)
	if err == nil || err.Error() != "composer-not-empty" {
		t.Fatalf("RunAnswer error=%v, want composer-not-empty", err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("CLI sent input despite non-empty composer; log stat error=%v", err)
	}
}

func TestRunAnswerExplainsOpenCodexQuestionPicker(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	log := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	screen, err := os.ReadFile(filepath.Join("testdata", "codex-question-two-opened.txt"))
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"running"}]\n' ;;
  "pane read") printf '%%b' %q ;;
  "pane send"|"pane send-key") echo called >> %q ;;
  *) exit 0 ;;
esac
`, string(screen), log)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	_, err = RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", "", 0, "ordinary answer", false, false)
	want := "question-picker-open: use answer --question <questionId> <n>"
	if err == nil || err.Error() != want {
		t.Fatalf("RunAnswer error=%v, want %q", err, want)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("CLI sent input while question picker was open; log stat error=%v", err)
	}
}

func TestResumedCodexUsesLaunchReadyUntilFirstPaneEvent(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	const pane = "pn_44444444-4444-4444-4444-444444444444"
	const worklane = "wl_44444444-4444-4444-4444-444444444444"
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	const launchID = "launch-resume-pending-test"
	launch := launchFile{Agent: "codex", ResumeSessionID: "codex:01234567-89ab-cdef-0123-456789abcdef", CreatedAt: time.Now().UTC()}
	if err := writePaneLaunchForTest(t, home, launchID, launch, worklane); err != nil {
		t.Fatal(err)
	}
	db := hireTestDB(home)
	if _, err := db.ClaimLaunch("test", launchID, time.Now().UTC(), 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TransitionLaunchForOrigin("test", launchID, "ready", pane); err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, pane, hiredPaneRecord{LaunchID: launchID, Agent: "codex", WorklaneID: worklane, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	marker := filepath.Join(tmp, "submitted")
	calls := filepath.Join(tmp, "calls")
	emptyScreen := filepath.Join(tmp, "codex-live-idle.txt")
	runningScreen := filepath.Join("..", "control", "testdata", "codex-running.txt")
	if err := os.WriteFile(emptyScreen, []byte("  Worked for 2s • 21:54\n⚠ Heads up, you have less than 50% of your 5h limit left. Run /status for a breakdown.\n                         ⚠ 5h limit: 48% left · resets at 22:51 · /status\n› Ask Codex to do anything\n  GPT-6 Luna medium · /tmp/project · Check agent-office rehire\n  ← for agents · ? for shortcuts                                    ⚠ 4 warnings · f2 to view\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
status=''; [ -f %q ] && status=running
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","title":"Rehired Codex","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentStatus":"%%s"}]\n' "$status" ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") if [ -f %q ]; then cat %q; else cat %q; fi ;;
  "pane send") printf 'send\n' >> %q ;;
  "pane send-key") touch %q; printf 'enter\n' >> %q ;;
  "events --json") exec sleep 5 ;;
  *) exit 0 ;;
esac
`, marker, pane, worklane, pane, worklane, marker, runningScreen, emptyScreen, calls, marker, calls)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	var waited WaitResult
	if err := RunWait(context.Background(), cli, "/tmp/zentty.sock", worklane, pane, 40, time.Second, func(result WaitResult) error {
		waited = result
		return nil
	}, home); err != nil || waited.Event != "idle" {
		t.Fatalf("wait result=%+v err=%v, want idle", waited, err)
	}
	listed, err := ListHiredAgents(context.Background(), home, cli, "/tmp/zentty.sock", worklane, "")
	if err != nil || len(listed) != 1 || listed[0].State != "idle" {
		t.Fatalf("hired output=%+v err=%v, want idle", listed, err)
	}
	result, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", worklane, pane, "", "", 0, "Continue the conversation", false, false, home)
	if err != nil || result.Status != "answered" {
		logData, _ := os.ReadFile(filepath.Join(home, "logs", "control.log"))
		t.Fatalf("answer result=%+v err=%v, want answered; control log=%s", result, err, logData)
	}
	data, err := os.ReadFile(calls)
	if err != nil || !strings.Contains(string(data), "send\n") || !strings.Contains(string(data), "enter\n") {
		t.Fatalf("Codex input was not sent: calls=%q err=%v", data, err)
	}
	client, err := hiredStateClient(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PutPane(statedb.Pane{SessionID: "codex:01234567-89ab-cdef-0123-456789abcdef", Tool: "codex", PaneID: pane, WorklaneID: worklane}); err != nil {
		t.Fatal(err)
	}
	if _, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", worklane, pane, "codex", "", 0, "Should not be sent while working", false, false, home); err == nil || err.Error() != "agent-busy" {
		t.Fatalf("answer after first running hook event err=%v, want agent-busy", err)
	}
	menuBytes, err := os.ReadFile(filepath.Join("..", "control", "testdata", "codex-permission-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if prompt, ok := parseScreen("codex", string(menuBytes)); !ok || len(prompt.Options) != 3 {
		t.Fatalf("resumed Codex menu prompt=%+v ok=%t, want recognized options", prompt, ok)
	}
	menuTarget := targetPane{Agent: "codex", AgentPID: os.Getpid(), HiredRecord: true, ResumePending: true}
	if got := resolveHiredAgentState(&menuTarget, string(menuBytes)); got != "needs-input" {
		t.Fatalf("resumed Codex menu state=%q, want needs-input", got)
	}
	trustScreen := "Quick safety check: Is this a project you created or one you trust?\n\n❯ No, exit\n  Yes, I trust this folder\n\nenter to confirm · esc to cancel"
	trustTarget := targetPane{Agent: "claude", AgentPID: os.Getpid(), HiredRecord: true, ResumePending: true}
	if got := resolveHiredAgentState(&trustTarget, trustScreen); got != "needs-input" {
		t.Fatalf("resumed Claude trust state=%q, want needs-input", got)
	}
}

func TestRunAnswerReportsSuccessWhenCodexClosesPanel(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	alive := filepath.Join(tmp, "alive")
	log := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	if err := os.WriteFile(alive, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	screen := "› previous request\n• previous response\n  Worked for 1s\n› Ask Codex to do anything\n  GPT-5.6 · directory"
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token")
    if [ "$(cat %q)" = "1" ]; then printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"idle"}]\n'; else printf '[]\n'; fi ;;
  "list --json") printf '[]\n' ;;
  "pane read") printf '%%b' %q ;;
  "pane send") echo send >> %q ;;
  "pane send-key") echo Enter >> %q; printf '0' > %q ;;
  *) exit 0 ;;
esac
`, alive, screen, log, log, alive)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "codex", "", 0, "/quit", false, false)
	if err != nil || got.Status != "answered" || !got.Exited {
		t.Fatalf("RunAnswer=%#v err=%v, want answered with exited=true", got, err)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(calls) != "send\nEnter\n" {
		t.Fatalf("Codex quit calls=%q, want send then Enter", calls)
	}
}

func TestRunAnswerReportsSuccessWhenClaudeExitsAfterMessage(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	alive := filepath.Join(tmp, "alive")
	log := filepath.Join(tmp, "calls")
	cli := filepath.Join(tmp, "zentty")
	if err := os.WriteFile(alive, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token")
    if [ "$(cat %q)" = "1" ]; then printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]\n'; else printf '[]\n'; fi ;;
  "list --json") printf '[]\n' ;;
  "pane read") printf 'Claude composer' ;;
  "pane send") echo send >> %q; printf '0' > %q ;;
  *) exit 0 ;;
esac
`, alive, log, alive)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "claude", "", 0, "/exit", false, false)
	if err != nil || got.Status != "answered" || !got.Exited {
		t.Fatalf("RunAnswer=%#v err=%v, want answered with exited=true", got, err)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil || string(calls) != "send\n" {
		t.Fatalf("Claude exit send log=%q err=%v", calls, readErr)
	}
}

func TestWaitAndAnswerRejectEmptyOrInvalidPaneID(t *testing.T) {
	for _, pane := range []string{"", "bad-id", "pn_"} {
		t.Run(fmt.Sprintf("pane_%q", pane), func(t *testing.T) {
			err := RunWait(context.Background(), "unused", "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", pane, 40, time.Second, func(WaitResult) error { return nil })
			if err == nil || err.Error() != "invalid-pane" {
				t.Fatalf("RunWait error=%v, want invalid-pane", err)
			}
			_, err = RunAnswer(context.Background(), "unused", "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", pane, "claude", "", 0, "bye", false, false)
			if err == nil || err.Error() != "invalid-pane" {
				t.Fatalf("RunAnswer error=%v, want invalid-pane", err)
			}
		})
	}
}

func TestRunAnswerRejectsScreenChangeWithoutRunningOnNonCodex(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	tmp := t.TempDir()
	state := filepath.Join(tmp, "state")
	if err := os.WriteFile(state, []byte("idle composer"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Claude","agentStatus":"idle"}]\n' ;;
  "pane read") cat %q ;;
  "pane send") printf 'new message\n' > %q ;;
  *) exit 0 ;;
esac
`, state, state)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111", "pn_11111111-1111-1111-1111-111111111111", "claude", "", 0, "hello", false, false)
	if err == nil || err.Error() != "agent-not-started" || got.Status != "" {
		t.Fatalf("RunAnswer=%#v err=%v, want agent-not-started", got, err)
	}
}

func TestLastCodexReplySkipsComposerAndHints(t *testing.T) {
	screen := "› Reply with exactly the word BLUE and nothing else. Do not run any commands.\n• BLUE\n  Worked for <1s • 20:26\n› Ask Codex to do anything\n  GPT-5.6-Luna low · ~/projects/demo · Reply READY\n  ← for agents · ? for shortcuts"
	if got := lastCodexReply(screen); got != "BLUE" {
		t.Fatalf("lastCodexReply=%q, want BLUE", got)
	}
}

func TestLastCodexReplyKeepsMultilineBlockAndRequiresWorkedFor(t *testing.T) {
	screen := "› Old request\n• OLD\nWorked for 1s\n› Reply with exactly the word BLUE and nothing else.\n• 1 2 3 4 5 6 7 8 9 10\n  11 12 13 14 15 16 17 18 19 20\n  DONE\n  Worked for <1s • 20:38\n› Ask Codex to do anything\n  GPT-5.6 · ⚠ 3 warnings · f2 to view"
	want := "1 2 3 4 5 6 7 8 9 10\n11 12 13 14 15 16 17 18 19 20\nDONE"
	if got := lastCodexReply(screen); got != want {
		t.Fatalf("multiline lastCodexReply=%q, want %q", got, want)
	}
	withoutCompletion := strings.Replace(screen, "  Worked for <1s • 20:38", "", 1)
	if got := lastCodexReply(withoutCompletion); got != "" {
		t.Fatalf("unterminated lastCodexReply=%q, want empty", got)
	}
}

func TestLastCodexReplyOmitsTipLine(t *testing.T) {
	screen := "› Write the numbers … DONE2. Do not run any commands.\n• 1 2 3 … 40\n  DONE2\n  └ Tip: When goals are enabled, use /goal to set or inspect the objective for a long-running task.\n  Worked for 2s • 20:47"
	if got := lastCodexReply(screen); got != "1 2 3 … 40\nDONE2" {
		t.Fatalf("lastCodexReply=%q, want answer without tip", got)
	}
}

func TestEmitWaitReadsExpandedCodexTail(t *testing.T) {
	tmp := t.TempDir()
	fixture := filepath.Join(tmp, "screen")
	log := filepath.Join(tmp, "tails")
	screen := "› Reply with exactly the word BLUE and nothing else. Do not run any commands.\n• BLUE\n  Worked for <1s • 20:26\n› Ask Codex to do anything\n  GPT-5.6-Luna low · ~/projects/demo · Reply READY\n  ← for agents · ? for shortcuts"
	if err := os.WriteFile(fixture, []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(tmp, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pane read") case "$*" in *"--lines 80"*) echo 80 >> %q ;; *) echo 10 >> %q ;; esac; cat %q ;;
  *) exit 0 ;;
esac
`, log, log, fixture)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var got WaitResult
	err := emitWait(func(r WaitResult) error { got = r; return nil }, context.Background(), "pn_11111111-1111-1111-1111-111111111111", targetPane{Agent: "Codex", Token: "token"}, "idle", 10, cli, "/tmp/zentty.sock", "wl_11111111-1111-1111-1111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastReply != "" || got.Screen != screen {
		t.Fatalf("emitWait reply=%q screen=%q", got.LastReply, got.Screen)
	}
	tails, _ := os.ReadFile(log)
	if !strings.Contains(string(tails), "80") || !strings.Contains(string(tails), "10") {
		t.Fatalf("read tails = %q", tails)
	}
}

func fakeWaitCLI(t *testing.T, logPath, row string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf 'list\n' >> %q; printf '[%s]\n' %q ;;
  "list --json") printf '[]\n' ;;
  "pane read") : ;;
  "events --json") exec sleep 10 ;;
  *) exit 0 ;;
esac
`, logPath, row, row)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeCodexSubmitCLI(t *testing.T, startsOnEnter bool) (string, string) {
	t.Helper()
	tmp := t.TempDir()
	cli := filepath.Join(tmp, "zentty")
	log := filepath.Join(tmp, "calls")
	status := filepath.Join(tmp, "status")
	enterCount := filepath.Join(tmp, "enters")
	if err := os.WriteFile(status, []byte("idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := ""
	if startsOnEnter {
		start = fmt.Sprintf(`n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q; [ "$n" -ge 2 ] && printf 'running' > %q || :`, enterCount, enterCount, enterCount, status)
	} else {
		start = fmt.Sprintf(`n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q`, enterCount, enterCount, enterCount)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pane send-key")
    case "$*" in *" C-c") echo C-c >> %q ;; *" Enter") echo Enter >> %q; %s ;; esac ;;
  "pane send") echo send >> %q ;;
  "list --include-control-token") state=$(cat %q); printf '[{"id":"pn_11111111-1111-1111-1111-111111111111","worklaneID":"wl_11111111-1111-1111-1111-111111111111","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"%%s"}]\n' "$state" ;;
  "pane read") printf 'composer' ;;
  *) exit 0 ;;
esac
`, log, log, start, log, status)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return cli, log
}

func TestParseCodexQuestionQueueAndPickerFixtures(t *testing.T) {
	queue, err := os.ReadFile(filepath.Join("testdata", "codex-question-queue.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !codexQuestionQueueVisible(string(queue)) {
		t.Fatal("live queue fixture was not recognized")
	}
	opened, err := os.ReadFile(filepath.Join("testdata", "codex-question-opened.txt"))
	if err != nil {
		t.Fatal(err)
	}
	picker, ok := parseCodexQuestionPicker(string(opened))
	if !ok || picker.Title != "Pick a fruit" || picker.Selected != 1 || !reflect.DeepEqual(picker.Options, []string{"Apple", "Banana", "Cherry", "Other"}) {
		t.Fatalf("opened picker = %#v, ok=%t", picker, ok)
	}
	twoOpened, err := os.ReadFile(filepath.Join("testdata", "codex-question-two-opened.txt"))
	if err != nil {
		t.Fatal(err)
	}
	picker, ok = parseCodexQuestionPicker(string(twoOpened))
	if !ok || picker.Title != "Pick a fruit" || picker.Position != 1 || picker.Total != 2 || !reflect.DeepEqual(picker.Options, []string{"Apple", "Banana", "Cherry", "Other"}) {
		t.Fatalf("two-question picker = %#v, ok=%t", picker, ok)
	}
	lastOpened, err := os.ReadFile(filepath.Join("testdata", "codex-question-last-opened.txt"))
	if err != nil {
		t.Fatal(err)
	}
	picker, ok = parseCodexQuestionPicker(string(lastOpened))
	if !ok || picker.Title != "Pick a size" || picker.Position != 2 || picker.Total != 2 || !reflect.DeepEqual(picker.Options, []string{"Small", "Large", "Other"}) {
		t.Fatalf("last-question picker = %#v, ok=%t", picker, ok)
	}
	middle := "Queued follow-up inputs\n2 of 3\nPick a size\n› 1. Small\n  2. Large\n  3. Other\nenter submit   ⇧→ prev question   ⇧← next question\n"
	picker, ok = parseCodexQuestionPicker(middle)
	if !ok || picker.Position != 2 || picker.Total != 3 {
		t.Fatalf("middle-question picker = %#v, ok=%t", picker, ok)
	}
	answered, err := os.ReadFile(filepath.Join("testdata", "codex-question-answered.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if codexQuestionQueueVisible(string(answered)) {
		t.Fatal("answered fixture still has an open question queue")
	}

	blocking := false
	b, err := json.Marshal(WaitResult{Event: "question", PaneID: testHiredPane, QuestionID: `["request_user_input_async","call_x",0]`, Title: "Pick a fruit", QuestionOptions: []string{"Apple", "Banana"}, Blocking: &blocking, TurnRunning: true})
	if err != nil {
		t.Fatal(err)
	}
	want := `"blocking":false`
	if !strings.Contains(string(b), want) || !strings.Contains(string(b), `"options":["Apple","Banana"]`) || !strings.Contains(string(b), `"turnRunning":true`) {
		t.Fatalf("question event JSON = %s", b)
	}
	ordinary, err := json.Marshal(WaitResult{Event: "idle", PaneID: testHiredPane, TS: "now"})
	if err != nil || strings.Contains(string(ordinary), `"options"`) {
		t.Fatalf("ordinary wait JSON = %s err=%v", ordinary, err)
	}
}

func TestParseCodexQuestionPickerAllowsWrappedOptionLabels(t *testing.T) {
	screen := "Queued follow-up inputs\n1 of 1\nChoose the long option\n› 1. A deliberately long label that wraps\n    onto the next terminal row\n  2. Other\nenter submit   ⇧→ main prompt\n"
	picker, ok := parseCodexQuestionPicker(screen)
	if !ok || picker.Title != "Choose the long option" || len(picker.Options) != 2 {
		t.Fatalf("wrapped picker = %#v, ok=%t", picker, ok)
	}
}

func TestRunWaitWithQuestionsEmitsOpenCodexQuestion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	session := "testcodexquestion"
	rolloutDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "25")
	if err := os.MkdirAll(rolloutDir, 0700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(rolloutDir, "rollout-"+session+".jsonl")
	writeCodexQuestionRollout(t, rollout)
	row := `{"id":"` + testHiredPane + `","worklaneID":"` + testHiredWL + `","title":"Question agent","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"running","sessionId":"codex:` + session + `"}`
	cli := fakeWaitCLI(t, filepath.Join(t.TempDir(), "calls"), row)
	var got WaitResult
	err := RunWaitWithQuestions(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, 40, time.Second, func(result WaitResult) error {
		got = result
		return nil
	}, "")
	if err != nil {
		t.Fatalf("RunWaitWithQuestions: %v", err)
	}
	if got.Event != "question" || got.QuestionID != `["request_user_input_async","call_x",0]` || got.Title != "Pick a fruit" || !reflect.DeepEqual(got.QuestionOptions, []string{"Apple", "Banana", "Cherry", "Other"}) || !got.TurnRunning || got.Blocking == nil || *got.Blocking {
		t.Fatalf("question event = %#v", got)
	}
}

func TestRunAnswerQuestionOpensSelectsAndConfirmsInRollout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rolloutDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "25")
	if err := os.MkdirAll(rolloutDir, 0700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(rolloutDir, "rollout-testcodexquestion.jsonl")
	writeCodexQuestionRollout(t, rollout)
	queue, _ := filepath.Abs(filepath.Join("testdata", "codex-question-queue.txt"))
	opened, _ := filepath.Abs(filepath.Join("testdata", "codex-question-opened.txt"))
	answered, _ := filepath.Abs(filepath.Join("testdata", "codex-question-answered.txt"))
	openedMark := filepath.Join(t.TempDir(), "opened")
	answeredMark := filepath.Join(t.TempDir(), "answered")
	keyLog := filepath.Join(t.TempDir(), "keys")
	cliLog := filepath.Join(t.TempDir(), "cli")
	replyText := `<send_user_message_question_reply>[{"answer":"Banana","question":"Pick a fruit","questionItemId":"[\"request_user_input_async\",\"call_x\",0]"}]</send_user_message_question_reply>`
	replyBytes, err := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]string{"type": "input_text", "text": replyText}}}})
	if err != nil {
		t.Fatal(err)
	}
	reply := string(replyBytes)
	cli := filepath.Join(t.TempDir(), "zentty")
	row := `{"id":"` + testHiredPane + `","worklaneID":"` + testHiredWL + `","title":"Question agent","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"running","sessionId":"codex:testcodexquestion"}`
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$1 $2" in
  "list --include-control-token") printf '[%s]\n' %q ;;
  "list --json") printf '[]\n' ;;
  "pane read") if [ -f %q ]; then cat %q; elif [ -f %q ]; then cat %q; else cat %q; fi ;;
  "pane send-key") case "$*" in *" S-Left") touch %q; printf 'S-Left\n' >> %q ;; *" Down") printf 'Down\n' >> %q ;; *" Enter") touch %q; printf 'Enter\n' >> %q; printf '%%s\n' %q >> %q ;; esac ;;
  *) exit 0 ;;
esac
`, cliLog, row, row, answeredMark, answered, openedMark, opened, queue, openedMark, keyLog, keyLog, answeredMark, keyLog, reply, rollout)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	meta := &controlLogMeta{proc: "cli", op: "answer", pane: testHiredPane, worklane: testHiredWL}
	result, reason, err := runAnswerQuestion(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, `["request_user_input_async","call_x",0]`, 2, "", "", meta)
	if err != nil {
		calls, _ := os.ReadFile(cliLog)
		t.Fatalf("RunAnswerQuestion: reason=%s err=%v calls=%s", reason, err, calls)
	}
	if result.Status != "answered" || result.QuestionID != `["request_user_input_async","call_x",0]` {
		t.Fatalf("answer result = %#v", result)
	}
	keys, err := os.ReadFile(keyLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(keys)); !reflect.DeepEqual(got, []string{"S-Left", "Down", "Enter"}) {
		t.Fatalf("sent keys = %q", keys)
	}
	_, reason, err = runAnswerQuestion(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, `["request_user_input_async","call_x",0]`, 2, "", "", meta)
	if err == nil || err.Error() != "question-closed" || reason != "question-closed" {
		t.Fatalf("answering closed question reason=%q err=%v", reason, err)
	}
	keysAfterClose, err := os.ReadFile(keyLog)
	if err != nil || string(keysAfterClose) != string(keys) {
		t.Fatalf("closed question sent more keys: %q err=%v", keysAfterClose, err)
	}
}

func TestRunAnswerQuestionUsesOtherForCustomText(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rolloutDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "25")
	if err := os.MkdirAll(rolloutDir, 0700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(rolloutDir, "rollout-testcodexquestion.jsonl")
	writeCodexQuestionRollout(t, rollout)
	queue, _ := filepath.Abs(filepath.Join("testdata", "codex-question-queue.txt"))
	opened, _ := filepath.Abs(filepath.Join("testdata", "codex-question-opened.txt"))
	answered, _ := filepath.Abs(filepath.Join("testdata", "codex-question-answered.txt"))
	openedMark := filepath.Join(t.TempDir(), "opened")
	answeredMark := filepath.Join(t.TempDir(), "answered")
	enterCount := filepath.Join(t.TempDir(), "enters")
	keyLog := filepath.Join(t.TempDir(), "keys")
	sendLog := filepath.Join(t.TempDir(), "sent-text")
	replyText := `<send_user_message_question_reply>[{"answer":"Dragonfruit","question":"Pick a fruit","questionItemId":"[\"request_user_input_async\",\"call_x\",0]"}]</send_user_message_question_reply>`
	replyBytes, err := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]string{"type": "input_text", "text": replyText}}}})
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "zentty")
	row := `{"id":"` + testHiredPane + `","worklaneID":"` + testHiredWL + `","title":"Question agent","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"running","sessionId":"codex:testcodexquestion"}`
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[%%s]\n' %q ;;
  "list --json") printf '[]\n' ;;
  "pane read") if [ -f %q ]; then cat %q; elif [ -f %q ]; then cat %q; else cat %q; fi ;;
  "pane send-key")
    case "$*" in
      *" S-Left") touch %q; printf 'S-Left\n' >> %q ;;
      *" Down") printf 'Down\n' >> %q ;;
      *" Enter") n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q; printf 'Enter\n' >> %q; if [ "$n" -ge 2 ]; then touch %q; printf '%%s\n' %q >> %q; fi ;;
    esac ;;
  "pane send") printf '%%s\n' "$*" >> %q ;;
  *) exit 0 ;;
esac
`, row, answeredMark, answered, openedMark, opened, queue, openedMark, keyLog, keyLog, enterCount, enterCount, enterCount, keyLog, answeredMark, string(replyBytes), rollout, sendLog)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := RunAnswerQuestion(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, `["request_user_input_async","call_x",0]`, 4, "Dragonfruit", "")
	if err != nil {
		t.Fatalf("RunAnswerQuestion custom text: %v", err)
	}
	if result.Status != "answered" {
		t.Fatalf("answer result = %#v", result)
	}
	keys, _ := os.ReadFile(keyLog)
	if got := strings.Fields(string(keys)); !reflect.DeepEqual(got, []string{"S-Left", "Down", "Down", "Down", "Enter", "Enter"}) {
		t.Fatalf("sent keys = %q", keys)
	}
	sent, _ := os.ReadFile(sendLog)
	if !strings.Contains(string(sent), "Dragonfruit") {
		t.Fatalf("custom text was not sent: %q", sent)
	}
}

func TestRunAnswerQuestionStopsAfterPickerDidNotOpen(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rolloutDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "25")
	if err := os.MkdirAll(rolloutDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeCodexQuestionRollout(t, filepath.Join(rolloutDir, "rollout-testcodexquestion.jsonl"))
	queue, _ := filepath.Abs(filepath.Join("testdata", "codex-question-queue.txt"))
	keyLog := filepath.Join(t.TempDir(), "keys")
	row := `{"id":"` + testHiredPane + `","worklaneID":"` + testHiredWL + `","title":"Question agent","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"running","sessionId":"codex:testcodexquestion"}`
	cli := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[%%s]\n' %q ;;
  "list --json") printf '[]\n' ;;
  "pane read") cat %q ;;
  "pane send-key") printf '%%s\n' "$*" >> %q ;;
  *) exit 0 ;;
esac
`, row, queue, keyLog)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := RunAnswerQuestion(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, `["request_user_input_async","call_x",0]`, 2, "", "")
	if err == nil || err.Error() != "question-not-opened" || result.Status != "" {
		t.Fatalf("answer with unopened picker result=%#v err=%v", result, err)
	}
	keys, _ := os.ReadFile(keyLog)
	fields := strings.Fields(string(keys))
	if len(fields) == 0 || fields[len(fields)-1] != "S-Left" || strings.Count(string(keys), "S-Left") != 1 || strings.Contains(string(keys), " Down") || strings.Contains(string(keys), " Enter") {
		t.Fatalf("extra keys sent after picker failed to open: %q", keys)
	}
}

func TestRunAnswerQuestionUsesAlreadyOpenPickerAndNavigatesToSecondQuestion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rolloutDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "25")
	if err := os.MkdirAll(rolloutDir, 0700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(rolloutDir, "rollout-testcodexquestion.jsonl")
	writeCodexTwoQuestionRollout(t, rollout)
	first, err := os.ReadFile(filepath.Join("testdata", "codex-question-two-opened.txt"))
	if err != nil {
		t.Fatal(err)
	}
	firstPath := filepath.Join(t.TempDir(), "first-picker")
	if err := os.WriteFile(firstPath, first, 0600); err != nil {
		t.Fatal(err)
	}
	step := filepath.Join(t.TempDir(), "picker-step")
	keyLog := filepath.Join(t.TempDir(), "keys")
	cliLog := filepath.Join(t.TempDir(), "calls")
	replyText := `<send_user_message_question_reply>[{"answer":"Large","question":"Pick a size","questionItemId":"[\"request_user_input_async\",\"call_two\",1]"}]</send_user_message_question_reply>`
	replyBytes, err := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]string{"type": "input_text", "text": replyText}}}})
	if err != nil {
		t.Fatal(err)
	}
	second := "Queued follow-up inputs\n2 of 2\nPick a size\n› 1. Small\n  2. Large\n  3. Other\nenter submit   ⌃] skip   ⇧→ main prompt   ⇧← next question\n"
	secondPath := filepath.Join(t.TempDir(), "second-picker")
	if err := os.WriteFile(secondPath, []byte(second), 0600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "zentty")
	row := `{"id":"` + testHiredPane + `","worklaneID":"` + testHiredWL + `","title":"Question agent","controlToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","agentTool":"Codex","agentStatus":"running","sessionId":"codex:testcodexquestion"}`
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$1 $2" in
  "list --include-control-token") printf '[%%s]\n' %q ;;
  "list --json") printf '[]\n' ;;
  "pane read") if [ -f %q ]; then cat %q; else cat %q; fi ;;
  "pane send-key") case "$*" in *" S-Left") n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q; printf 'S-Left\n' >> %q ;; *" Down") printf 'Down\n' >> %q ;; *" Enter") printf 'Enter\n' >> %q; printf '%%s\n' %q >> %q ;; esac ;;
  *) exit 0 ;;
esac
`, cliLog, row, step, secondPath, firstPath, step, step, step, keyLog, keyLog, keyLog, string(replyBytes), rollout)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := RunAnswerQuestion(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, `["request_user_input_async","call_two",1]`, 2, "", "")
	if err != nil {
		calls, _ := os.ReadFile(cliLog)
		t.Fatalf("RunAnswerQuestion for second question: %v; calls=%s", err, calls)
	}
	if result.Status != "answered" || result.QuestionID != `["request_user_input_async","call_two",1]` {
		t.Fatalf("answer result = %#v", result)
	}
	keys, err := os.ReadFile(keyLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(keys)); !reflect.DeepEqual(got, []string{"S-Left", "Down", "Enter"}) {
		t.Fatalf("sent keys = %q", keys)
	}
}

func TestRestoreCodexQuestionComposerWalksBackToMainPromptAndVerifies(t *testing.T) {
	step := filepath.Join(t.TempDir(), "step")
	keys := filepath.Join(t.TempDir(), "keys")
	lastPath := filepath.Join(t.TempDir(), "last-picker")
	firstPath := filepath.Join(t.TempDir(), "first-picker")
	mainPromptPath := filepath.Join(t.TempDir(), "main-prompt")
	composerPath := filepath.Join(t.TempDir(), "composer")
	last := "Queued follow-up inputs\n2 of 2\nPick a size\n› 1. Small\n  2. Large\n  3. Other\nenter submit   ⇧→ prev question\n"
	first := "Queued follow-up inputs\n1 of 2\nPick a fruit\n› 1. Apple\n  2. Banana\n  3. Other\nenter submit   ⇧→ main prompt   ⇧← next question\n"
	mainPrompt := "Codex main prompt · ⇧→ main prompt\n"
	composer := "• Working (12s · esc to interrupt)\n› Ask Codex to do anything\n"
	if err := os.WriteFile(lastPath, []byte(last), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(firstPath, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPromptPath, []byte(mainPrompt), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composerPath, []byte(composer), 0600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pane read") n=0; [ -f %q ] && n=$(cat %q); case "$n" in 0) cat %q ;; 1) cat %q ;; 2) cat %q ;; *) cat %q ;; esac ;;
  "pane send-key") printf '%%s\n' "$*" >> %q; n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); printf '%%s' "$n" > %q ;;
esac
`, step, step, lastPath, firstPath, mainPromptPath, composerPath, keys, step, step, step)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if !restoreCodexQuestionComposer(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, "token", 2) {
		t.Fatal("restoreCodexQuestionComposer returned false")
	}
	got, err := os.ReadFile(keys)
	if err != nil || strings.Count(string(got), "S-Right") != 3 || strings.Contains(string(got), "M-Down") {
		t.Fatalf("back navigation keys=%q err=%v", got, err)
	}
}

func writeCodexTwoQuestionRollout(t *testing.T, path string) {
	t.Helper()
	rows := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-25T12:00:00Z","payload":{"type":"task_started"}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call_two","arguments":"{\"questions\":[{\"title\":\"Pick a fruit\",\"options\":[\"Apple\",\"Banana\",\"Cherry\"]},{\"title\":\"Pick a size\",\"options\":[\"Small\",\"Large\"]}]}"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_two","output":"{\"accepted\":true}"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
}

func writeCodexQuestionRollout(t *testing.T, path string) {
	t.Helper()
	rows := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-25T12:00:00Z","payload":{"type":"task_started"}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call_x","arguments":"{\"questions\":[{\"title\":\"Pick a fruit\",\"options\":[\"Apple\",\"Banana\",\"Cherry\"]}]}"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_x","output":"{\"accepted\":true}"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
}
