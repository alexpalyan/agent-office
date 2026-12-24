package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestScreenAnswerSupportsLocalAgyAndRejectsUncontrollableAgy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_OFFICE_HOME", home)
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	office := state.NewOffice(120, nil, nil, nil)
	const localID = "antigravity:screen-test"
	const otherID = "antigravity:uncontrollable"
	for _, id := range []string{localID, otherID} {
		_, _ = office.IngestEvent(map[string]any{"type": "session_started", "sessionId": id, "client": "antigravity"})
		office.SetScreenMenu(id, &state.ScreenMenu{
			Kind: "agy-file-edit", Question: "Allow creation of this file?\nFile: edit-target.txt",
			Options: []state.ScreenMenuOption{
				{Key: "1", Label: "Yes, allow creation", Safe: true, Selected: true},
				{Key: "2", Label: "Yes, and always allow non-workspace access", Safe: true},
				{Key: "3", Label: "No, deny creation", Safe: true},
			},
		})
	}
	office.SetLocalControllableSessions(map[string]string{localID: "test-pane"})

	currentPath := filepath.Join(home, "screen-current.json")
	afterPath := filepath.Join(home, "screen-after.json")
	commandsPath := filepath.Join(home, "pane-commands.log")
	fixture, err := os.ReadFile(filepath.Join("..", "control", "testdata", "agy-file-edit-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	current, _ := json.Marshal(map[string]string{"text": string(fixture)})
	after, _ := json.Marshal(map[string]string{"text": "> "})
	if err := os.WriteFile(currentPath, current, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(afterPath, after, 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(home, "zentty")
	list := `[{"id":"pn_12345678-1234-1234-1234-123456789abc","agentTool":"Antigravity","agentStatus":"needs-input"}]`
	script := "#!/bin/sh\n" +
		"case \"$1 $2\" in\n" +
		"'pane list') printf '%s' '" + list + "';;\n" +
		"'pane read') cat \"$SCREEN_CURRENT\";;\n" +
		"'pane send-key') printf '%s\\n' \"$6\" >> \"$PANE_COMMANDS\"; if [ \"$6\" = Enter ]; then cp \"$SCREEN_AFTER\" \"$SCREEN_CURRENT\"; fi;;\n" +
		"*) exit 8;;\n" +
		"esac\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeTestPaneSource(home, zentty.PaneRecord{
		SessionID: localID, Tool: "antigravity", PaneID: "pn_12345678-1234-1234-1234-123456789abc",
		Token:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Socket: filepath.Join(home, "zentty.sock"), WorklaneID: "wl_12345678-1234-1234-1234-123456789abc", CLI: cli,
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCREEN_CURRENT", currentPath)
	t.Setenv("SCREEN_AFTER", afterPath)
	t.Setenv("PANE_COMMANDS", commandsPath)

	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334, HomeDir: home}, nil, Options{Tokens: tokens, Office: office})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	post := func(id string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/sessions/"+id+"/screen-answer", strings.NewReader(`{"label":"Yes, allow creation"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := post(localID)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("local agy answer = %d, want 200", resp.StatusCode)
	}
	for _, session := range office.SessionsList(false) {
		if session.ID == localID && session.Main.NeedsYou != nil {
			t.Fatalf("successful answer did not clear screen menu: %+v", session.Main)
		}
	}
	commands, err := os.ReadFile(commandsPath)
	if err != nil || string(commands) != "Enter\n" {
		t.Fatalf("pane keys=%q err=%v", commands, err)
	}

	resp = post(otherID)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("uncontrollable agy answer = %d, want 409", resp.StatusCode)
	}
	commandsAfter, err := os.ReadFile(commandsPath)
	if err != nil || string(commandsAfter) != string(commands) {
		t.Fatalf("uncontrollable session sent keys: %q err=%v", commandsAfter, err)
	}
}

var testPaneRows = map[string]zentty.PaneRecord{}

func writeTestPaneSource(home string, p zentty.PaneRecord) error {
	if testPaneRows == nil {
		testPaneRows = map[string]zentty.PaneRecord{}
	}
	zentty.SetPaneSource(&zentty.PaneSource{Get: func(id string) (zentty.PaneRecord, bool, error) { v, ok := testPaneRows[id]; return v, ok, nil }, List: func() ([]zentty.PaneRecord, error) {
		out := []zentty.PaneRecord{}
		for _, v := range testPaneRows {
			out = append(out, v)
		}
		return out, nil
	}, Put: func(v zentty.PaneRecord) error { testPaneRows[v.SessionID] = v; return nil }, Delete: func(id string) error { delete(testPaneRows, id); return nil }})
	return zentty.WritePane(home, p)
}
