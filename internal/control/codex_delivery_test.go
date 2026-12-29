package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestParseCodexScreenFixtures(t *testing.T) {
	tests := []struct {
		file string
		kind CodexScreenKind
	}{
		{"codex-empty-input.txt", CodexScreenEmptyInput},
		{"codex-empty-input-codex-footer.txt", CodexScreenEmptyInput},
		{"codex-input-with-text.txt", CodexScreenInputWithText},
		{"codex-running.txt", CodexScreenRunning},
		{"codex-running-with-steer-transcript.txt", CodexScreenRunning},
		{"codex-running-with-wrapped-composer.txt", CodexScreenRunning},
		{"codex-permission-menu.txt", CodexScreenPermission},
		{"codex-computer-use-menu.txt", CodexScreenComputerUse},
		{"codex-interrupted.txt", CodexScreenInterrupted},
		{"codex-old-interrupted-current-menu.txt", CodexScreenPermission},
		{"codex-old-menu-current-menu.txt", CodexScreenPermission},
		{"codex-old-menu-current-empty.txt", CodexScreenEmptyInput},
		{"codex-old-interrupted-current-empty.txt", CodexScreenEmptyInput},
		{"codex-old-permission-current-empty.txt", CodexScreenEmptyInput},
		{"codex-old-running-current-empty.txt", CodexScreenEmptyInput},
		{"codex-enter-to-submit-menu.txt", CodexScreenPermission},
		{"codex-enter-to-confirm-menu.txt", CodexScreenPermission},
		{"codex-session-locked.txt", CodexScreenSessionLocked},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			got := ParseCodexScreen(string(data))
			if got.Kind != tc.kind {
				t.Fatalf("ParseCodexScreen() = %+v, want kind %q", got, tc.kind)
			}
			if tc.kind == CodexScreenInputWithText && got.InputText != "-office prompt" {
				t.Fatalf("input text = %q", got.InputText)
			}
			if tc.file == "codex-running-with-steer-transcript.txt" && (!got.ComposerEmpty || got.InputText != "") {
				t.Fatalf("transcript steer mistaken for composer: %+v", got)
			}
			if tc.file == "codex-running-with-wrapped-composer.txt" && normalizeComposerText(got.InputText) != "alpha beta gamma delta epsilon zeta eta theta" {
				t.Fatalf("wrapped composer text = %q", got.InputText)
			}
		})
	}
}

func TestParseCodexSessionLockMenuAndHistory(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "codex-session-locked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	menu := ParseCodexMenu(string(data))
	if menu == nil || menu.Kind != string(CodexScreenSessionLocked) || len(menu.Options) != 3 || menu.Options[0].Key != "r" || menu.Options[1].Key != "f" || menu.Options[2].Key != "q" {
		t.Fatalf("lock menu = %#v", menu)
	}
	history := "This conversation is open in another app\nClose it there and press R to continue here.\nr retry f fork q exit\n" + strings.Repeat("ordinary conversation history\n", 15) + "› Ask Codex to do anything\n›"
	if got := ParseCodexScreen(history); got.Kind == CodexScreenSessionLocked {
		t.Fatalf("historical lock text parsed as active: %+v", got)
	}
	if got := ParseCodexMenu(history); got != nil && got.Kind == string(CodexScreenSessionLocked) {
		t.Fatalf("historical lock text parsed as active menu: %+v", got)
	}
}

func TestParseCodexScreenIgnoresQuotedWorkingStatus(t *testing.T) {
	screen := "Earlier message said ‘esc to interrupt’ without a timer.\n\n›"
	if got := ParseCodexScreen(screen); got.Kind == CodexScreenRunning {
		t.Fatalf("quoted status line parsed as running: %+v", got)
	}
}

func TestParseCodexScreenRecognizesCodexRunningStatusShapes(t *testing.T) {
	for _, status := range []string{
		"• Working (2m 40s • esc to interrupt)",
		"• Reviewing approval request (3s · esc to interrupt)",
		"◦ Waiting for background terminal (1h 02m 03s • esc to interrupt)",
	} {
		screen := status + "\n› Ask Codex to do anything\n›"
		if got := ParseCodexScreen(screen); got.Kind != CodexScreenRunning {
			t.Errorf("status %q parsed as %+v, want running", status, got)
		}
	}
	quoted := "The message said ‘esc to interrupt’ but no timer is shown.\n› Ask Codex to do anything\n›"
	if got := ParseCodexScreen(quoted); got.Kind == CodexScreenRunning {
		t.Fatalf("quoted phrase without timer parsed as running: %+v", got)
	}
}

func TestParseCodexScreenAllowsBackgroundTerminalSuffix(t *testing.T) {
	status := "Working (12s • esc to interrupt) · 2 background terminals running · /ps to view · /stop to close"
	screen := status + "\n› Ask Codex to do anything\n›"
	if got := ParseCodexScreen(screen); got.Kind != CodexScreenRunning {
		t.Fatalf("background terminal suffix parsed as %+v, want running", got)
	}
	finished := "1 background terminal running · /ps to view · /stop to close\n› Ask Codex to do anything\n›"
	if got := ParseCodexScreen(finished); got.Kind == CodexScreenRunning {
		t.Fatalf("background terminal without active-turn marker parsed as running: %+v", got)
	}
}

func TestParseCodexMenusAndHideAlways(t *testing.T) {
	for _, tc := range []struct {
		file, question string
		labels         []string
	}{
		{"codex-permission-menu.txt", "Would you like to run the following command?\nEnvironment: local\nReason: Allow touch to create the requested empty file?\n$ touch temporary-marker.txt", []string{"Yes, proceed", "Yes, and don't ask again", "No, and tell Codex what to do differently"}},
		{"codex-computer-use-menu.txt", "Allow this computer action?", []string{"Allow", "Always allow", "Cancel"}},
		{"codex-computer-use-chrome.txt", "Allow Computer Use to use \"Google Chrome\"?\nApp: Google Chrome", []string{"Allow", "Always allow", "Cancel"}},
		{"codex-computer-use-agent-office.txt", "Allow Computer Use to use \"Agent Office\"?\nApp: Agent Office", []string{"Allow", "Always allow", "Cancel"}},
		{"codex-old-interrupted-current-menu.txt", "Would you like to run the following command?\n$ rm -rf /tmp/no", []string{"Yes, proceed", "No"}},
	} {
		data, err := os.ReadFile(filepath.Join("testdata", tc.file))
		if err != nil {
			t.Fatal(err)
		}
		menu := ParseCodexMenu(string(data))
		if menu == nil {
			t.Fatalf("%s: no active menu", tc.file)
		}
		if menu.Question != tc.question || len(menu.Options) != len(tc.labels) {
			t.Fatalf("%s: menu = %+v", tc.file, menu)
		}
		if len(tc.labels) == 1 && tc.labels[0] == "" {
			continue
		}
		for i, label := range tc.labels {
			if menu.Options[i].Label != label {
				t.Fatalf("%s option %d = %+v", tc.file, i, menu.Options[i])
			}
			if menu.Options[i].Safe != (tc.file != "codex-computer-use-menu.txt" && tc.file != "codex-computer-use-chrome.txt" && tc.file != "codex-computer-use-agent-office.txt" || label == "Allow" || label == "Cancel") {
				t.Fatalf("%s option safety = %+v", tc.file, menu.Options[i])
			}
		}
	}
	readFixture := func(name string) *ScreenMenu {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return ParseCodexMenu(string(data))
	}
	if sameCodexMenu(*readFixture("codex-permission-command-a.txt"), *readFixture("codex-permission-command-b.txt")) {
		t.Fatal("distinct commands with same title/options must not match")
	}
	if sameCodexMenu(*readFixture("codex-computer-use-chrome.txt"), *readFixture("codex-computer-use-agent-office.txt")) {
		t.Fatal("different Computer Use apps must not match")
	}
	if shortcut := readFixture("codex-permission-shortcut.txt").Options[0].Shortcut; shortcut != "y" {
		t.Fatalf("shortcut = %q, want y", shortcut)
	}
	long := "Would you like to run the following command?\n$ " + strings.Repeat("x", 600) + "\n› 1. Yes, proceed\n  2. No"
	if menu := ParseCodexMenu(long); menu == nil || len([]rune(menu.Question)) != 500 {
		t.Fatalf("long question was not clamped to 500 characters: %#v", menu)
	}
	if ParseCodexMenu("Conversation interrupted\n› Ask Codex to do anything") != nil {
		t.Fatal("stale menu/interruption should not be treated as active menu")
	}
}

func TestParseCodexWrappedApprovalOptionAndLongCommand(t *testing.T) {
	wrapped, err := os.ReadFile(filepath.Join("testdata", "codex-permission-wrapped-option.txt"))
	if err != nil {
		t.Fatal(err)
	}
	menu := ParseCodexMenu(string(wrapped))
	wantWrapped := "Yes, and don't ask again for commands that start with npm exec -- some-tool --workspace /tmp/demo --allow-read /tmp/demo/files (p)"
	if menu == nil || len(menu.Options) != 3 || menu.Options[1].Label != wantWrapped || menu.Options[2].Label != "No, and tell Codex what to do differently (esc)" {
		t.Fatalf("wrapped approval menu = %#v", menu)
	}
	history := "• Earlier I asked: Would you like to run the following command?\n  $ rm -rf build\n› 1. Yes, proceed (y)\n  2. No (esc)\n• Ran rm -rf build\n• Next step\n" + string(wrapped)
	menu = ParseCodexMenu(history)
	if menu == nil || len(menu.Options) != 3 || !strings.Contains(menu.Question, "run a long command") || menu.Options[1].Label != wantWrapped {
		t.Fatalf("current approval menu after history = %#v", menu)
	}

	long, err := os.ReadFile(filepath.Join("testdata", "codex-permission-long-command.txt"))
	if err != nil {
		t.Fatal(err)
	}
	menu = ParseCodexMenu(string(long))
	if menu == nil || len(menu.Options) != 3 || !strings.Contains(menu.Question, "Would you like to run the following command?") || !strings.Contains(menu.Question, "$ npm exec -- some-tool") {
		t.Fatalf("long-command approval menu lost its beginning or options: %#v", menu)
	}
}

func TestParseCodexSendInputModal(t *testing.T) {
	for _, file := range []string{"codex-send-input-selected-1.txt", "codex-send-input-selected-2.txt", "codex-send-input-long.txt"} {
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		screen := string(data)
		menu := ParseCodexMenu(screen)
		if menu == nil || len(menu.Options) != 2 || !strings.Contains(menu.Question, "Environment: local") || menu.Options[1].Label != "No, and tell Codex what to do differently (esc)" {
			t.Fatalf("%s menu = %#v", file, menu)
		}
		wantSelected := 0
		if file == "codex-send-input-selected-2.txt" {
			wantSelected = 1
		}
		if selectedCodexOption(menu.Options) != wantSelected {
			t.Fatalf("%s selected option = %#v", file, menu.Options)
		}
	}
	data, err := os.ReadFile(filepath.Join("testdata", "codex-unknown-modal.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if menu := ParseCodexModal(string(data)); menu == nil || len(menu.Options) != 2 || !strings.Contains(menu.Question, "frobnicate") {
		t.Fatalf("unknown menu = %#v", menu)
	}
	for _, file := range []string{"codex-idle-brief-in-transcript.txt", "codex-idle-numbered-transcript.txt"} {
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		if menu := ParseCodexModal(string(data)); menu != nil {
			t.Fatalf("%s parsed as active menu: %#v", file, menu)
		}
		if menu := ParseCodexMenu(string(data)); menu != nil {
			t.Fatalf("%s parsed by ParseCodexMenu: %#v", file, menu)
		}
	}
	data, err = os.ReadFile(filepath.Join("testdata", "codex-enter-to-confirm-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	menu := ParseCodexMenu(string(data))
	if menu == nil || len(menu.Options) != 2 || menu.Question != "› Allow this action?" {
		t.Fatalf("enter-to-confirm menu = %#v", menu)
	}
}

func TestAnswerCodexMenuRechecksScreenBeforeKey(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "same menu", true: "changed screen"}[changed], func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("AGENT_OFFICE_HOME", home)
			cli, logPath := fakeCodexPane(t, home, "codex-permission-menu.txt", "Codex")
			_ = cli
			if err := writeControlPane(home, zentty.PaneRecord{SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: filepath.Join(home, "zentty")}); err != nil {
				t.Fatal(err)
			}
			listPath := os.Getenv("PANE_LIST")
			if err := os.WriteFile(listPath, paneJSON(testAgyPane, "", ""), 0o600); err != nil {
				t.Fatal(err)
			}
			if changed {
				if err := os.WriteFile(os.Getenv("PANE_BEFORE"), []byte(`{"text":"› Ask Codex to do anything"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			data, err := os.ReadFile(filepath.Join("testdata", "codex-permission-menu.txt"))
			if err != nil {
				t.Fatal(err)
			}
			menu := ParseCodexMenu(string(data))
			if menu == nil {
				t.Fatal("fixture menu did not parse")
			}
			result := AnswerCodexMenu(context.Background(), "codex:thread-id", *menu, "Yes, proceed", Request{SessionState: "needs-you"})
			if changed {
				if result.OK || result.Reason != "screen-changed" {
					t.Fatalf("result=%+v", result)
				}
				if _, err := os.Stat(logPath); !os.IsNotExist(err) {
					t.Fatalf("sent a key on changed screen: %v", err)
				}
				return
			}
			if !result.OK {
				t.Fatalf("result=%+v", result)
			}
			args, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(args), " Enter\n") {
				t.Fatalf("key command = %q", args)
			}
		})
	}
	t.Run("explicit shortcut confirms directly", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("AGENT_OFFICE_HOME", home)
		_, logPath := fakeCodexPane(t, home, "codex-permission-shortcut.txt", "Codex")
		if err := writeControlPane(home, zentty.PaneRecord{SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: filepath.Join(home, "zentty")}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("PANE_LIST"), paneJSON(testAgyPane, "Codex", "needs-input"), 0o600); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join("testdata", "codex-permission-shortcut.txt"))
		if err != nil {
			t.Fatal(err)
		}
		menu := ParseCodexMenu(string(data))
		got := AnswerCodexMenu(context.Background(), "codex:thread-id", *menu, "Yes, proceed (y)", Request{})
		if !got.OK {
			t.Fatalf("result=%+v", got)
		}
		args, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(args), " y\n") {
			t.Fatalf("key command = %q", args)
		}
	})
	t.Run("number moves selection then confirms after reread", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("AGENT_OFFICE_HOME", home)
		_, logPath := fakeCodexPane(t, home, "codex-permission-command-a.txt", "Codex")
		if err := writeControlPane(home, zentty.PaneRecord{SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: filepath.Join(home, "zentty")}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("PANE_LIST"), paneJSON(testAgyPane, "Codex", "needs-input"), 0o600); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join("testdata", "codex-permission-command-a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		menu := ParseCodexMenu(string(data))
		if menu == nil {
			t.Fatal("baseline menu did not parse")
		}
		after, err := os.ReadFile(filepath.Join("testdata", "codex-permission-selected-second.txt"))
		if err != nil {
			t.Fatal(err)
		}
		afterJSON, _ := json.Marshal(map[string]string{"text": string(after)})
		afterPath := filepath.Join(home, "after-down.json")
		if err := os.WriteFile(afterPath, afterJSON, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SCREEN_AFTER_DOWN", afterPath)
		readLog := filepath.Join(home, "reads.log")
		t.Setenv("READ_LOG", readLog)
		got := AnswerCodexMenu(context.Background(), "codex:thread-id", *menu, "No", Request{})
		if !got.OK {
			t.Fatalf("result=%+v", got)
		}
		log, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(log), " Down\n") || !strings.Contains(string(log), " Enter\n") {
			t.Fatalf("keys = %q", log)
		}
		reads, err := os.ReadFile(readLog)
		if err != nil {
			t.Fatal(err)
		}
		if count := strings.Count(string(reads), "read"); count != 3 {
			t.Fatalf("screen reads=%d, want initial + after arrow + before Enter", count)
		}
	})
}

func TestInspectCodexMenuReadsOnlyWhenZenttyStatusIsEmptyOrNeedsInput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_OFFICE_HOME", home)
	cli, _ := fakeCodexPane(t, home, "codex-permission-menu.txt", "Codex")
	if err := writeControlPane(home, zentty.PaneRecord{SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli}); err != nil {
		t.Fatal(err)
	}
	readLog := filepath.Join(home, "read.log")
	t.Setenv("READ_LOG", readLog)
	got, result := InspectCodexMenu(context.Background(), "codex:thread-id", Request{SessionState: "working"})
	if got != nil || result.Reason != "not-needs-input" {
		t.Fatalf("running status result=%+v menu=%+v", result, got)
	}
	if _, err := os.Stat(readLog); !os.IsNotExist(err) {
		t.Fatalf("read screen despite explicit running status: %v", err)
	}
	if err := os.WriteFile(os.Getenv("PANE_LIST"), paneJSON(testAgyPane, "", ""), 0o600); err != nil {
		t.Fatal(err)
	}
	got, result = InspectCodexMenu(context.Background(), "codex:thread-id", Request{SessionState: "working"})
	if !result.OK || got == nil {
		t.Fatalf("empty status should inspect screen, result=%+v menu=%+v", result, got)
	}
	if data, err := os.ReadFile(readLog); err != nil || len(data) == 0 {
		t.Fatalf("did not inspect screen with empty status: %q err=%v", data, err)
	}
}

func TestAnswerCodexMenuRejectsDifferentCommandWithSameChoices(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_OFFICE_HOME", home)
	_, logPath := fakeCodexPane(t, home, "codex-permission-command-b.txt", "Codex")
	if err := writeControlPane(home, zentty.PaneRecord{SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: filepath.Join(home, "zentty")}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("PANE_LIST"), paneJSON(testAgyPane, "Codex", "needs-input"), 0o600); err != nil {
		t.Fatal(err)
	}
	expectedBytes, err := os.ReadFile(filepath.Join("testdata", "codex-permission-command-a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	expected := ParseCodexMenu(string(expectedBytes))
	if expected == nil {
		t.Fatal("expected menu did not parse")
	}
	got := AnswerCodexMenu(context.Background(), "codex:thread-id", *expected, "Yes, proceed", Request{})
	if got.OK || got.Reason != "screen-changed" {
		t.Fatalf("result=%+v", got)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("sent a key for a different command: %v", err)
	}
}

func TestDeliverCodexRetriesRemoteWhenDaemonIsRunning(t *testing.T) {
	for _, tc := range []struct {
		name, queueError, daemonOutput string
	}{
		{name: "embedded app-server error", queueError: "cannot queue through an embedded app server while a local app-server daemon is running; use --remote"},
		{name: "daemon version reports running", queueError: "queue failed", daemonOutput: "running (pid 1234)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			bin := fakeCodexCLI(t, home)
			t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CODEX_LOG", filepath.Join(home, "codex.log"))
			t.Setenv("CODEX_QUEUE_ERROR", tc.queueError)
			t.Setenv("CODEX_DAEMON_OUTPUT", tc.daemonOutput)
			got := Deliver(context.Background(), Request{SessionID: "codex:thread-id", Tool: "codex", Text: "-x test"})
			if !got.OK {
				t.Fatalf("Deliver() = %+v", got)
			}
			data, err := os.ReadFile(os.Getenv("CODEX_LOG"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) < 2 || !strings.Contains(lines[len(lines)-1], "--remote=unix:// queue --thread=thread-id --message=-x test") {
				t.Fatalf("Codex calls = %q", lines)
			}
		})
	}
}

func TestDeliverCodexUsesScreenCheckedPaneFallback(t *testing.T) {
	for _, tc := range []struct {
		name, screen string
		interrupted  bool
		agentTool    string
		emptyTool    bool
		wantOK       bool
		wantReason   string
	}{
		{name: "fresh empty session", screen: "codex-empty-input.txt", wantOK: true},
		{name: "interrupted turn with empty composer", screen: "codex-old-interrupted-current-empty.txt", interrupted: true, wantOK: true},
		{name: "stale menu does not block empty composer", screen: "codex-old-menu-current-empty.txt", wantOK: true},
		{name: "stale running status does not block empty composer", screen: "codex-old-running-current-empty.txt", wantOK: true},
		{name: "stale interrupted cannot override current menu", screen: "codex-old-interrupted-current-menu.txt", wantReason: "screen-unknown"},
		{name: "stale menu cannot override current menu", screen: "codex-old-menu-current-menu.txt", wantReason: "screen-unknown"},
		{name: "unknown screen fails closed", screen: "codex-permission-menu.txt", wantReason: "screen-unknown"},
		{name: "interrupted without empty composer fails closed", screen: "codex-interrupted.txt", interrupted: true, wantReason: "screen-unknown"},
		{name: "owner text in composer fails closed", screen: "codex-input-with-text.txt", wantReason: "screen-unknown"},
		{name: "missing agent tool accepted for Codex placeholder", screen: "codex-empty-input.txt", emptyTool: true, wantOK: true},
		{name: "missing agent tool accepted for Codex footer", screen: "codex-empty-input-codex-footer.txt", emptyTool: true, wantOK: true},
		{name: "missing agent tool needs positive Codex screen", screen: "codex-generic-empty-input.txt", emptyTool: true, wantReason: "screen-unknown"},
		{name: "stale permission does not block empty composer", screen: "codex-old-permission-current-empty.txt", wantOK: true},
		{name: "other agent tool refused", screen: "codex-empty-input.txt", agentTool: "Claude", wantReason: "not-in-office"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			codex := fakeCodexCLI(t, home)
			t.Setenv("PATH", filepath.Dir(codex)+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CODEX_LOG", filepath.Join(home, "codex.log"))
			t.Setenv("CODEX_QUEUE_ERROR", "no rollout found for thread id")
			agentTool := tc.agentTool
			if agentTool == "" && !tc.emptyTool {
				agentTool = "Codex"
			}
			cli, logPath := fakeCodexPane(t, home, tc.screen, agentTool)
			if err := writeControlPane(home, zentty.PaneRecord{
				SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane,
				Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli,
			}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENT_OFFICE_HOME", home)
			got := Deliver(context.Background(), Request{SessionID: "codex:thread-id", Tool: "codex", Text: "-office prompt", AfterInterrupt: tc.interrupted})
			if got.OK != tc.wantOK || got.Reason != tc.wantReason {
				t.Fatalf("Deliver() = %+v, want ok=%v reason=%q", got, tc.wantOK, tc.wantReason)
			}
			commands, err := os.ReadFile(logPath)
			if !tc.wantOK {
				if err == nil {
					t.Fatalf("pane received input on unrecognized screen: %q", commands)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			text := string(commands)
			if !strings.Contains(text, "pane send --no-enter") || !strings.Contains(text, "-- -office prompt") || !strings.Contains(text, "pane send-key") || !strings.Contains(text, " Enter") {
				t.Fatalf("pane commands = %q", text)
			}
			if tc.interrupted {
				if _, err := os.Stat(os.Getenv("CODEX_LOG")); !os.IsNotExist(err) {
					t.Fatalf("after-interrupt path should bypass codex queue; log stat err=%v", err)
				}
			}
		})
	}
}

func TestSteerCodexDuringTurnForcesOnlyAfterVerifiedEmptyComposer(t *testing.T) {
	home := t.TempDir()
	cli, logPath := fakeCodexPane(t, home, "codex-running.txt", "Codex")
	after, err := os.ReadFile(filepath.Join("testdata", "codex-running-with-prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	afterJSON, _ := json.Marshal(map[string]string{"text": string(after)})
	if err := os.WriteFile(os.Getenv("PANE_AFTER"), afterJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	readLog := filepath.Join(home, "reads.log")
	t.Setenv("READ_LOG", readLog)
	if err := writeControlPane(home, zentty.PaneRecord{
		SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane,
		Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli,
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_HOME", home)
	got := SteerCodexDuringTurn(context.Background(), "codex:thread-id", "-fix this")
	if !got.OK {
		t.Fatalf("SteerCodexDuringTurn() = %+v", got)
	}
	commands, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(commands)
	if !strings.Contains(text, "pane send --force --no-enter") || !strings.Contains(text, "-- -fix this") || !strings.Contains(text, "pane send-key --force") || !strings.Contains(text, " Enter") {
		t.Fatalf("pane commands = %q", text)
	}
	reads, err := os.ReadFile(readLog)
	if err != nil || strings.Count(string(reads), "read") != 2 {
		t.Fatalf("pane reads = %q err=%v, want fresh reads before and after input", reads, err)
	}
}

func TestSteerCodexDuringTurnNormalizesNewlinesAndAcceptsWrappedComposer(t *testing.T) {
	home := t.TempDir()
	cli, logPath := fakeCodexPane(t, home, "codex-running.txt", "Codex")
	afterJSON, _ := json.Marshal(map[string]string{"text": "• Working (3s · esc to interrupt)\n\n› alpha beta gamma\n  delta epsilon zeta\n  eta theta\n\n  GPT-6.2-Sol default · project\n"})
	if err := os.WriteFile(os.Getenv("PANE_AFTER"), afterJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeControlPane(home, zentty.PaneRecord{SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_HOME", home)
	got := SteerCodexDuringTurn(context.Background(), "codex:thread-id", "alpha beta gamma\ndelta epsilon zeta eta theta")
	if !got.OK {
		t.Fatalf("result=%+v", got)
	}
	commands, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(commands), "-- alpha beta gamma delta epsilon zeta eta theta") || !strings.Contains(string(commands), "pane send-key --force") {
		t.Fatalf("pane commands=%q", commands)
	}
}

func TestSteerCodexDuringTurnReportsTextLeftWhenVerificationChanges(t *testing.T) {
	home := t.TempDir()
	cli, logPath := fakeCodexPane(t, home, "codex-running.txt", "Codex")
	afterJSON, _ := json.Marshal(map[string]string{"text": "• Working (3s · esc to interrupt)\n\n› different text remains here\n\n  GPT-6.2-Sol default · project\n"})
	if err := os.WriteFile(os.Getenv("PANE_AFTER"), afterJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeControlPane(home, zentty.PaneRecord{SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_HOME", home)
	got := SteerCodexDuringTurn(context.Background(), "codex:thread-id", "expected text")
	if got.OK || got.Reason != "left-in-composer" {
		t.Fatalf("result=%+v, want left-in-composer", got)
	}
	commands, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(commands), "pane send --force --no-enter") || strings.Contains(string(commands), "pane send-key") {
		t.Fatalf("must leave input untouched and not submit: %q", commands)
	}
}

func TestSteerCodexDuringTurnRefusesNonEmptyComposer(t *testing.T) {
	home := t.TempDir()
	cli, logPath := fakeCodexPane(t, home, "codex-input-with-text.txt", "Codex")
	if err := writeControlPane(home, zentty.PaneRecord{
		SessionID: "codex:thread-id", Tool: "codex", PaneID: testAgyPane,
		Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli,
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_HOME", home)
	got := SteerCodexDuringTurn(context.Background(), "codex:thread-id", "do not overwrite")
	if got.OK || got.Reason != "screen-changed" {
		t.Fatalf("SteerCodexDuringTurn() = %+v, want screen-changed", got)
	}
	if commands, err := os.ReadFile(logPath); err == nil {
		t.Fatalf("sent to nonempty composer: %q", commands)
	}
}

func fakeCodexCLI(t *testing.T, home string) string {
	t.Helper()
	bin := filepath.Join(home, "codex")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"$CODEX_LOG\"\n" +
		"if [ \"$1\" = app-server ]; then printf '%s\\n' \"$CODEX_DAEMON_OUTPUT\"; exit 0; fi\n" +
		"if [ \"$1\" = --remote=unix:// ]; then exit 0; fi\n" +
		"printf '%s' \"$CODEX_QUEUE_ERROR\" >&2; exit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func fakeCodexPane(t *testing.T, home, beforeFixture, agentTool string) (string, string) {
	t.Helper()
	cli := filepath.Join(home, "zentty")
	logPath := filepath.Join(home, "pane.commands")
	before, err := os.ReadFile(filepath.Join("testdata", beforeFixture))
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join("testdata", "codex-input-with-text.txt"))
	if err != nil {
		t.Fatal(err)
	}
	listPath := filepath.Join(home, "pane-list.json")
	if err := os.WriteFile(listPath, paneJSON(testAgyPane, agentTool, "running"), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeJSON, _ := json.Marshal(map[string]string{"text": string(before)})
	afterJSON, _ := json.Marshal(map[string]string{"text": string(after)})
	if err := os.WriteFile(filepath.Join(home, "before.json"), beforeJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "after.json"), afterJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = 'pane list' ]; then cat \"$PANE_LIST\"\n" +
		"elif [ \"$1 $2\" = 'pane read' ]; then if [ -n \"${READ_LOG-}\" ]; then echo read >> \"$READ_LOG\"; fi; if [ -e \"$PANE_SENT\" ]; then cat \"$PANE_AFTER\"; else cat \"$PANE_BEFORE\"; fi\n" +
		"elif [ \"$1 $2\" = 'pane send' ]; then printf 'pane send' >> \"$PANE_LOG\"; printf ' %s' \"$@\" >> \"$PANE_LOG\"; printf '\\n' >> \"$PANE_LOG\"; touch \"$PANE_SENT\"\n" +
		"elif [ \"$1 $2\" = 'pane send-key' ]; then printf 'pane send-key' >> \"$PANE_LOG\"; printf ' %s' \"$@\" >> \"$PANE_LOG\"; printf '\\n' >> \"$PANE_LOG\"; if [ \"${5-}\" = Down ] && [ -n \"${SCREEN_AFTER_DOWN-}\" ]; then cp \"$SCREEN_AFTER_DOWN\" \"$PANE_BEFORE\"; fi\n" +
		"else exit 8; fi\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PANE_LIST", listPath)
	t.Setenv("PANE_BEFORE", filepath.Join(home, "before.json"))
	t.Setenv("PANE_AFTER", filepath.Join(home, "after.json"))
	t.Setenv("PANE_SENT", filepath.Join(home, "sent"))
	t.Setenv("PANE_LOG", logPath)
	return cli, logPath
}

func writeControlPane(home string, p zentty.PaneRecord) error {
	if !zenttySource {
		zentty.SetPaneSource(testPaneSource())
		zenttySource = true
	}
	return zentty.WritePane(home, p)
}

var zenttySource bool
