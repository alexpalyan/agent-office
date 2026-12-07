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

const (
	testAgySession = "antigravity:conversation-1"
	testAgyPane    = "pn_12345678-1234-1234-1234-123456789abc"
	testAgyToken   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testWorklane   = "wl_12345678-1234-1234-1234-123456789abc"
)

func TestDeliverAntigravitySendsOnlyForFreshIdlePane(t *testing.T) {
	home := t.TempDir()
	listJSON := filepath.Join(home, "panes.json")
	sendArgs := filepath.Join(home, "send.args")
	listLog := filepath.Join(home, "list.log")
	listArgs := filepath.Join(home, "list.args")
	cli := fakeZentty(t, home, listJSON, sendArgs, listLog)
	t.Setenv("LIST_ARGS", listArgs)
	writeAgyPaneRecord(t, home, cli)
	if err := os.WriteFile(listJSON, paneJSON(testAgyPane, "Antigravity", "idle"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_HOME", home)
	t.Setenv("ZENTTY_PANE_TOKEN", "ambient-secret-must-not-leak")
	text := "- prompt\nwith details"
	result := Deliver(context.Background(), Request{SessionID: testAgySession, Tool: "antigravity", Text: text})
	if !result.OK {
		t.Fatalf("Deliver() = %+v", result)
	}
	rawArgs, err := os.ReadFile(sendArgs)
	if err != nil {
		t.Fatal(err)
	}
	args := splitNUL(rawArgs)
	want := []string{"pane", "send", "--pane-id=" + testAgyPane, "--pane-token=" + testAgyToken, "--", text}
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
	tests := []struct {
		name, tool, status string
		present            bool
		wantReason         string
	}{
		{name: "starting", tool: "Antigravity", status: "starting", present: true, wantReason: "not-idle"},
		{name: "running", tool: "Antigravity", status: "running", present: true, wantReason: "not-idle"},
		{name: "missing agentTool", status: "idle", present: true, wantReason: "not-idle"},
		{name: "missing pane", present: false, wantReason: "not-in-zentty"},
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
			got := Deliver(context.Background(), Request{SessionID: testAgySession, Tool: "antigravity", Text: "do not send"})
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
	if got.OK || got.Reason != "not-in-zentty" {
		t.Fatalf("Deliver() = %+v", got)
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
		"elif [ \"$1 $2\" = 'pane send' ]; then\n" +
		"  printf '%s\\0' \"$@\" > \"$SEND_ARGS\"\n" +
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
