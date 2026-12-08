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
		})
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
		{name: "other agent tool refused", screen: "codex-empty-input.txt", agentTool: "Claude", wantReason: "not-in-zentty"},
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
			if err := zentty.WritePane(home, zentty.PaneRecord{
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
		"elif [ \"$1 $2\" = 'pane read' ]; then if [ -e \"$PANE_SENT\" ]; then cat \"$PANE_AFTER\"; else cat \"$PANE_BEFORE\"; fi\n" +
		"elif [ \"$1 $2\" = 'pane send' ]; then printf 'pane send' >> \"$PANE_LOG\"; printf ' %s' \"$@\" >> \"$PANE_LOG\"; printf '\\n' >> \"$PANE_LOG\"; touch \"$PANE_SENT\"\n" +
		"elif [ \"$1 $2\" = 'pane send-key' ]; then printf 'pane send-key' >> \"$PANE_LOG\"; printf ' %s' \"$@\" >> \"$PANE_LOG\"; printf '\\n' >> \"$PANE_LOG\"\n" +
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
