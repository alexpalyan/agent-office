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
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/zentty"
	"github.com/alexpalyan/agent-office/web"
)

func TestInterruptEndpointRequiresUIAndControllableOwnedSession(t *testing.T) {
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
	sessionID := "123e4567-e89b-12d3-a456-426614174000"
	if _, msg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": sessionID, "client": "claude"}); msg != "" {
		t.Fatal(msg)
	}
	_, _ = office.IngestEvent(map[string]any{"type": "agent_working", "sessionId": sessionID, "status": "running"})
	srv := New(config.Runtime{}, nil, Options{Tokens: tokens, Office: office})
	call := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/sessions/"+sessionID+"/interrupt", nil)
		req.Host = "127.0.0.1"
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr
	}
	if got := call(""); got.Code != http.StatusUnauthorized {
		t.Fatalf("without UI token status=%d body=%s", got.Code, got.Body.String())
	}
	if got := call(tokens.UIToken); got.Code != http.StatusConflict || got.Body.String() == "" {
		t.Fatalf("uncontrollable status=%d body=%s", got.Code, got.Body.String())
	}
	if ownedInterruptSession(state.Session{ID: "foreign/" + sessionID, Origin: "local", Client: "claude", Controllable: true}) {
		t.Fatal("accepted a session whose id has a foreign origin")
	}
}

func TestInterruptEndpointUpdatesStateOnlyAfterEscape(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_OFFICE_HOME", home)
	listPath := filepath.Join(home, "panes.json")
	argsPath := filepath.Join(home, "send.args")
	cli := filepath.Join(home, "zentty")
	script := "#!/bin/sh\nif [ \"$1 $2\" = 'pane list' ]; then cat \"$PANE_LIST\"; elif [ \"$1 $2\" = 'pane send-key' ]; then printf '%s\\0' \"$@\" > \"$SEND_ARGS\"; else exit 9; fi\n"
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PANE_LIST", listPath)
	t.Setenv("SEND_ARGS", argsPath)
	const sessionID = "codex:interrupt-test"
	const paneID = "pn_12345678-1234-1234-1234-123456789abc"
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const worklane = "wl_12345678-1234-1234-1234-123456789abc"
	if err := zentty.WritePane(home, zentty.PaneRecord{SessionID: sessionID, Tool: "codex", PaneID: paneID, Token: token, Socket: filepath.Join(home, "zentty.sock"), WorklaneID: worklane, CLI: cli}); err != nil {
		t.Fatal(err)
	}
	writeStatus := func(status string) {
		t.Helper()
		data := []byte(`[{"id":"` + paneID + `","agentTool":"Codex","agentStatus":"` + status + `"}]`)
		if err := os.WriteFile(listPath, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeStatus("running")
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	db, err := chat.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
	office.ConfigureStorage(home, nil, db, nil)
	if _, msg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": sessionID, "client": "codex"}); msg != "" {
		t.Fatal(msg)
	}
	_, _ = office.IngestEvent(map[string]any{"type": "agent_working", "sessionId": sessionID, "status": "long task"})
	office.SetLocalControllableSessions(map[string]string{sessionID: paneID})
	srv := New(config.Runtime{HomeDir: home}, nil, Options{Tokens: tokens, Office: office})
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/sessions/"+sessionID+"/interrupt", nil)
		req.Host = "127.0.0.1"
		req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr
	}
	response := post()
	if response.Code != http.StatusOK {
		t.Fatalf("interrupt status=%d body=%s", response.Code, response.Body.String())
	}
	var result control.Result
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || !result.OK {
		t.Fatalf("interrupt response=%s err=%v", response.Body.String(), err)
	}
	var found *state.Session
	for _, candidate := range office.SessionsList(false) {
		if candidate.ID == sessionID {
			copy := candidate
			found = &copy
		}
	}
	if found == nil || found.Main.State != "idle" || found.Main.LastStatus != "interrupted from the office" {
		t.Fatalf("main state after interrupt=%+v", found)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil || string(args) != "pane\x00send-key\x00--pane-id="+paneID+"\x00--pane-token="+token+"\x00Escape\x00" {
		t.Fatalf("send-key args=%q err=%v", args, err)
	}
	messages, err := db.GetMessages(chat.GetMessagesOptions{Limit: 10})
	if err != nil || len(messages) != 1 || !strings.Contains(messages[0].Text, "stopped from the office") {
		t.Fatalf("interrupt chat line=%+v err=%v", messages, err)
	}
	_ = os.Remove(argsPath)
	writeStatus("idle")
	response = post()
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "already-idle") {
		t.Fatalf("already idle response status=%d body=%s", response.Code, response.Body.String())
	}
	messages, err = db.GetMessages(chat.GetMessagesOptions{Limit: 10})
	if err != nil || len(messages) != 1 {
		t.Fatalf("already-idle added a chat line: %+v err=%v", messages, err)
	}
}

func TestOwnedInterruptSessionValidatesToolAndScopedID(t *testing.T) {
	for _, tc := range []struct {
		session state.Session
		want    bool
	}{
		{state.Session{ID: "session-uuid", Client: "claude"}, true},
		{state.Session{ID: "work/session-uuid", Origin: "work", Client: "claude"}, true},
		{state.Session{ID: "other/session-uuid", Origin: "work", Client: "claude"}, false},
		{state.Session{ID: "work/codex:thread", Origin: "work", Client: "codex"}, true},
		{state.Session{ID: "work/codex:bad/path", Origin: "work", Client: "codex"}, false},
		{state.Session{ID: "unknown:thread", Client: "other"}, false},
	} {
		if got := ownedInterruptSession(tc.session); got != tc.want {
			t.Errorf("ownedInterruptSession(%+v)=%v want %v", tc.session, got, tc.want)
		}
	}
}
