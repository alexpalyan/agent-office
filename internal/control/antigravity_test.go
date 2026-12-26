package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

const (
	testAgySession = "antigravity:conversation-1"
	testAgyPane    = "pn_12345678-1234-1234-1234-123456789abc"
	testAgyToken   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testWorklane   = "wl_12345678-1234-1234-1234-123456789abc"
)

func TestDeliverAntigravitySendsOnlyForFreshIdlePane(t *testing.T) {
	zentty.SetPaneSource(testPaneSource())
	t.Cleanup(func() { zentty.SetPaneSource(nil) })
	home := t.TempDir()
	listJSON := filepath.Join(home, "panes.json")
	sendArgs := filepath.Join(home, "send.args")
	listLog := filepath.Join(home, "list.log")
	listArgs := filepath.Join(home, "list.args")
	cli := fakeZentty(t, home, listJSON, sendArgs, listLog)
	t.Setenv("LIST_ARGS", listArgs)
	writeAgyPaneRecord(t, home, cli)
	if err := os.WriteFile(listJSON, paneJSON(testAgyPane, "", ""), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_HOME", home)
	t.Setenv("ZENTTY_PANE_TOKEN", "ambient-secret-must-not-leak")
	text := "- prompt\nwith details"
	result := Deliver(context.Background(), Request{SessionID: testAgySession, Tool: "antigravity", Text: text, SessionState: "idle"})
	if !result.OK {
		t.Fatalf("Deliver() = %+v", result)
	}
	rawArgs, err := os.ReadFile(sendArgs)
	if err != nil {
		t.Fatal(err)
	}
	args := splitNUL(rawArgs)
	want := []string{"pane", "send", "--force", "--pane-id=" + testAgyPane, "--pane-token=" + testAgyToken, "--", text}
	if !equalStrings(args, want) {
		t.Fatalf("send args=%q, want %q", args, want)
	}
	logBytes, err := os.ReadFile(listLog)
	if err != nil {
		t.Fatal(err)
	}
	argsBytes, err := os.ReadFile(listArgs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logBytes), "ambient-secret") || !strings.Contains(string(logBytes), "token=unset") || !strings.Contains(string(argsBytes), "--worklane-id="+testWorklane) {
		t.Fatalf("list invocation environment/args=%q", logBytes)
	}
}

func TestDeliverAntigravityNeverSendsForNonIdleOrMissingPane(t *testing.T) {
	zentty.SetPaneSource(testPaneSource())
	t.Cleanup(func() { zentty.SetPaneSource(nil) })
	tests := []struct {
		name, tool, status, officeState string
		present                         bool
		wantReason                      string
	}{
		{name: "starting", tool: "Antigravity", status: "starting", present: true, wantReason: "not-idle"},
		{name: "running", tool: "Antigravity", status: "running", present: true, wantReason: "not-idle"},
		{name: "office says running", officeState: "working", present: true, wantReason: "not-idle"},
		{name: "missing agentTool", status: "starting", present: true, wantReason: "not-idle"},
		{name: "missing pane", present: false, wantReason: "not-in-office"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			listJSON := filepath.Join(home, "panes.json")
			sendArgs := filepath.Join(home, "send.args")
			listLog := filepath.Join(home, "list.log")
			cli := fakeZentty(t, home, listJSON, sendArgs, listLog)
			writeAgyPaneRecord(t, home, cli)
			var output []byte
			if tc.present {
				output = paneJSON(testAgyPane, tc.tool, tc.status)
			} else {
				output = []byte(`[]`)
			}
			if err := os.WriteFile(listJSON, output, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENT_OFFICE_HOME", home)
			got := Deliver(context.Background(), Request{SessionID: testAgySession, Tool: "antigravity", Text: "do not send", SessionState: tc.officeState})
			if got.OK || got.Reason != tc.wantReason {
				t.Fatalf("Deliver() = %+v, want reason %q", got, tc.wantReason)
			}
			if _, err := os.Stat(sendArgs); !os.IsNotExist(err) {
				t.Fatalf("send was called: %v", err)
			}
		})
	}
}

func TestDeliverAntigravityMissingPaneFile(t *testing.T) {
	t.Setenv("AGENT_OFFICE_HOME", t.TempDir())
	got := Deliver(context.Background(), Request{SessionID: testAgySession, Tool: "antigravity", Text: "x"})
	if got.OK || got.Reason != "pane store unavailable" {
		t.Fatalf("Deliver() = %+v", got)
	}
}

func TestInterruptUsesFreshPaneAndOnlySendsEscapeWhenRunning(t *testing.T) {
	zentty.SetPaneSource(testPaneSource())
	t.Cleanup(func() { zentty.SetPaneSource(nil) })
	tests := []struct {
		name, tool, status, agentTool, wantReason string
		present                                   bool
		wantSend                                  bool
	}{
		{name: "running", tool: "Codex", status: "running", agentTool: "Codex", present: true, wantSend: true},
		{name: "office running fallback", tool: "Antigravity", status: "", agentTool: "", present: true, wantSend: true},
		{name: "idle", tool: "Antigravity", status: "idle", agentTool: "Antigravity", present: true, wantReason: "already-idle"},
		{name: "starting", tool: "Claude", status: "starting", agentTool: "Claude", present: true, wantReason: "not-running"},
		{name: "office state fallback", status: "", present: true, wantSend: true},
		{name: "foreign tool", tool: "Claude", status: "running", agentTool: "Codex", present: true, wantReason: "not-in-office"},
		{name: "missing pane", present: false, wantReason: "pane-unavailable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			argsFile := filepath.Join(home, "send.args")
			cli := fakeZentty(t, home, filepath.Join(home, "panes.json"), argsFile, filepath.Join(home, "list.log"))
			sid, tool := "claude-session", "claude"
			if tc.tool == "Codex" {
				sid, tool = "codex:thread", "codex"
			}
			if tc.tool == "Antigravity" {
				sid, tool = "antigravity:conversation", "antigravity"
			}
			if tc.present {
				if err := zentty.WritePane(home, zentty.PaneRecord{SessionID: sid, Tool: tool, PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli}); err != nil {
					t.Fatal(err)
				}
				var body []byte
				if tc.agentTool == "" {
					body = []byte(`[{"id":"` + testAgyPane + `","agentStatus":"` + tc.status + `"}]`)
				} else {
					body = paneJSON(testAgyPane, tc.agentTool, tc.status)
				}
				if err := os.WriteFile(filepath.Join(home, "panes.json"), body, 0600); err != nil {
					t.Fatal(err)
				}
				if tc.tool == "Codex" && tc.status == "running" {
					readData, _ := json.Marshal(map[string]string{"text": "Working (3s · esc to interrupt)"})
					readPath := filepath.Join(home, "read.json")
					if err := os.WriteFile(readPath, readData, 0600); err != nil {
						t.Fatal(err)
					}
					t.Setenv("SCREEN_JSON", readPath)
				}
			}
			t.Setenv("AGENT_OFFICE_HOME", home)
			req := Request{SessionID: sid, Tool: tool}
			if tc.status == "" && tc.wantSend {
				req.SessionState = "working"
			}
			got := Interrupt(context.Background(), req)
			if got.OK != tc.wantSend && !(tc.wantReason == "already-idle" && got.OK) || got.Reason != tc.wantReason {
				t.Fatalf("Interrupt() = %+v", got)
			}
			data, err := os.ReadFile(argsFile)
			if tc.wantSend {
				if err != nil {
					t.Fatal("send-key was not called")
				}
				want := []string{"pane", "send-key", "--pane-id=" + testAgyPane, "--pane-token=" + testAgyToken, "Escape"}
				if !equalStrings(splitNUL(data), want) {
					t.Fatalf("send-key args=%q, want %q", splitNUL(data), want)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("unexpected send-key: err=%v args=%q", err, data)
			}
		})
	}
}

func TestInterruptTimeout(t *testing.T) {
	zentty.SetPaneSource(testPaneSource())
	t.Cleanup(func() { zentty.SetPaneSource(nil) })
	home := t.TempDir()
	cli := fakeZentty(t, home, filepath.Join(home, "panes.json"), filepath.Join(home, "send.args"), filepath.Join(home, "list.log"))
	sid := "codex:timeout"
	if err := zentty.WritePane(home, zentty.PaneRecord{SessionID: sid, Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "panes.json"), paneJSON(testAgyPane, "Codex", "running"), 0600); err != nil {
		t.Fatal(err)
	}
	readData, _ := json.Marshal(map[string]string{"text": "Working (3s · esc to interrupt)"})
	readPath := filepath.Join(home, "read.json")
	if err := os.WriteFile(readPath, readData, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCREEN_JSON", readPath)
	t.Setenv("AGENT_OFFICE_HOME", home)
	t.Setenv("INTERRUPT_SLEEP", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	got := Interrupt(ctx, Request{SessionID: sid, Tool: "codex"})
	if got.OK || got.Reason != "timeout" {
		t.Fatalf("Interrupt() = %+v", got)
	}
}

func TestInterruptScreenReadTimeout(t *testing.T) {
	zentty.SetPaneSource(testPaneSource())
	t.Cleanup(func() { zentty.SetPaneSource(nil) })
	home := t.TempDir()
	cli := fakeZentty(t, home, filepath.Join(home, "panes.json"), filepath.Join(home, "send.args"), filepath.Join(home, "list.log"))
	sid := "codex:read-timeout"
	if err := zentty.WritePane(home, zentty.PaneRecord{SessionID: sid, Tool: "codex", PaneID: testAgyPane, Token: testAgyToken, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: testWorklane, CLI: cli}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "panes.json"), paneJSON(testAgyPane, "Codex", "running"), 0600); err != nil {
		t.Fatal(err)
	}
	readData, _ := json.Marshal(map[string]string{"text": "Working (3s · esc to interrupt)"})
	readPath := filepath.Join(home, "read.json")
	if err := os.WriteFile(readPath, readData, 0600); err != nil {
		t.Fatal(err)
	}
	startedPath := filepath.Join(home, "read-started")
	t.Setenv("SCREEN_JSON", readPath)
	t.Setenv("READ_SLEEP", "5")
	t.Setenv("READ_STARTED", startedPath)
	t.Setenv("AGENT_OFFICE_HOME", home)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	got := Interrupt(ctx, Request{SessionID: sid, Tool: "codex"})
	if got.OK || got.Reason != "timeout" {
		t.Fatalf("Interrupt() = %+v, want timeout", got)
	}
	if _, err := os.Stat(startedPath); err != nil {
		t.Fatalf("fake pane read did not start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "send.args")); !os.IsNotExist(err) {
		t.Fatalf("sent a key despite timed out screen read: %v", err)
	}
}

func TestInterruptRejectsMalformedIDsAndUnsupportedTool(t *testing.T) {
	for _, request := range []Request{
		{SessionID: "claude:session", Tool: "claude"},
		{SessionID: "codex:folder/session", Tool: "codex"},
		{SessionID: "antigravity:", Tool: "antigravity"},
		{SessionID: "gemini:session", Tool: "gemini"},
	} {
		result := Interrupt(context.Background(), request)
		if result.OK || result.Reason == "" {
			t.Errorf("Interrupt(%+v)=%+v", request, result)
		}
	}
}

func fakeZentty(t *testing.T, home, listJSON, sendArgs, listLog string) string {
	t.Helper()
	cli := filepath.Join(home, "zentty")
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = 'pane list' ]; then\n" +
		"  printf '%s\\0' \"$@\" > \"$LIST_ARGS\"\n" +
		"  printf 'token=%s socket=%s\\n' \"${ZENTTY_PANE_TOKEN-unset}\" \"$ZENTTY_INSTANCE_SOCKET\" > \"$LIST_LOG\"\n" +
		"  cat \"$LIST_JSON\"\n" +
		"elif [ \"$1 $2\" = 'pane read' ]; then\n" +
		"  if [ -n \"${READ_SLEEP-}\" ]; then touch \"$READ_STARTED\"; exec /bin/sleep \"$READ_SLEEP\"; fi\n" +
		"  if [ -n \"${SCREEN_JSON-}\" ]; then cat \"$SCREEN_JSON\"; elif [ -e \"$READ_AFTER_SEND\" ] && [ -e \"$SEND_ARGS\" ]; then cat \"$SCREEN_AFTER_SEND\"; else cat \"$SCREEN_BEFORE_SEND\"; fi\n" +
		"elif [ \"$1 $2\" = 'pane send' ]; then\n" +
		"  printf '%s\\0' \"$@\" > \"$SEND_ARGS\"\n" +
		"elif [ \"$1 $2\" = 'pane send-key' ]; then\n" +
		"  printf '%s\\0' \"$@\" > \"$SEND_ARGS\"\n" +
		"  if [ -n \"${INTERRUPT_SLEEP-}\" ]; then exec /bin/sleep \"$INTERRUPT_SLEEP\"; fi\n" +
		"else exit 8; fi\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIST_JSON", listJSON)
	t.Setenv("SEND_ARGS", sendArgs)
	t.Setenv("LIST_LOG", listLog)
	t.Setenv("LIST_ARGS", filepath.Join(home, "list.args"))
	return cli
}

func writeAgyPaneRecord(t *testing.T, home, cli string) {
	t.Helper()
	if err := zentty.WritePane(home, zentty.PaneRecord{
		SessionID:  testAgySession,
		Tool:       "antigravity",
		PaneID:     testAgyPane,
		Token:      testAgyToken,
		Socket:     filepath.Join(home, "ipc", "zentty.sock"),
		WorklaneID: testWorklane,
		CLI:        cli,
	}); err != nil {
		t.Fatal(err)
	}
}

func paneJSON(id, tool, status string) []byte {
	entry := map[string]string{"id": id, "agentStatus": status}
	if tool != "" {
		entry["agentTool"] = tool
	}
	data, _ := json.Marshal([]map[string]string{entry})
	return data
}

func splitNUL(raw []byte) []string {
	parts := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	return parts
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func testPaneSource() *zentty.PaneSource {
	rows := map[string]zentty.PaneRecord{}
	return &zentty.PaneSource{Get: func(id string) (zentty.PaneRecord, bool, error) { p, ok := rows[id]; return p, ok, nil }, List: func() ([]zentty.PaneRecord, error) {
		out := []zentty.PaneRecord{}
		for _, p := range rows {
			out = append(out, p)
		}
		return out, nil
	}, Put: func(p zentty.PaneRecord) error { rows[p.SessionID] = p; return nil }, Delete: func(id string) error { delete(rows, id); return nil }}
}
