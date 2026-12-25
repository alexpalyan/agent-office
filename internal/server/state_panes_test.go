package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/authdb"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/stateclient"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/web"
)

func TestStatePaneEndpointsScopeClientsAndProtectTokens(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	clients, err := authdb.NewClientStore(db)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := clients.CreatePairing("work")
	if err != nil {
		t.Fatal(err)
	}
	clientRecord, err := clients.Join(pair.Code, tokens.OfficeToken)
	if err != nil {
		t.Fatal(err)
	}
	office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
	srv := New(config.Runtime{HomeDir: home}, nil, Options{Tokens: tokens, Clients: clients, Office: office, StateDB: db})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	clientHome := t.TempDir()
	if err := auth.WriteClientConfig(clientHome, auth.ClientConfig{Name: clientRecord.Name, URL: ts.URL, Key: clientRecord.Key}); err != nil {
		t.Fatal(err)
	}
	clientAPI, err := stateclient.New(clientHome, 0)
	if err != nil {
		t.Fatal(err)
	}
	ownerAPI := &hook.Client{BaseURL: ts.URL, Token: tokens.OfficeToken}
	ownerPut := func(body string) (int, error) {
		t.Helper()
		status, _, err := ownerAPI.DoSigned(http.MethodPost, "/state/panes", []byte(body), time.Second)
		return status, err
	}
	ownerPaneID := "pn_12345678-1234-1234-1234-123456789abc"
	clientPaneID := "pn_22345678-1234-1234-1234-123456789abc"
	ownerPaneToken := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	clientPaneToken := "1123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	status, err := ownerPut(`{"origin":"work","sessionId":"shared","tool":"claude","paneId":"` + ownerPaneID + `","token":"` + ownerPaneToken + `","socket":"/tmp/zentty.sock"}`)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("owner put status=%d err=%v", status, err)
	}
	status, err = ownerPut(`{"sessionId":"owner-only","tool":"claude","paneId":"` + ownerPaneID + `","token":"` + ownerPaneToken + `","socket":"/tmp/zentty.sock"}`)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("owner-only put status=%d err=%v", status, err)
	}
	if err := clientAPI.PutPane(statedb.Pane{Origin: "owner", SessionID: "shared", Tool: "codex", PaneID: clientPaneID, Token: clientPaneToken, Socket: "/tmp/zentty.sock"}); err != nil {
		t.Fatal(err)
	}
	ownerPane, err := db.GetPane("", "shared")
	if err != nil || ownerPane.PaneID != ownerPaneID {
		t.Fatalf("owner pane=%+v err=%v", ownerPane, err)
	}
	clientPane, err := clientAPI.GetPane("shared")
	if err != nil || clientPane.PaneID != clientPaneID || clientPane.Token != clientPaneToken {
		t.Fatalf("client pane=%+v err=%v", clientPane, err)
	}
	clientPanes, err := clientAPI.ListPanes("", "")
	if err != nil || len(clientPanes) != 1 || clientPanes[0].Origin != "work" || clientPanes[0].Token != clientPaneToken {
		t.Fatalf("client list=%+v err=%v", clientPanes, err)
	}
	filtered, err := clientAPI.ListPanes(clientPaneID, "")
	if err != nil || len(filtered) != 1 || filtered[0].PaneID != clientPaneID {
		t.Fatalf("paneId filter=%+v err=%v", filtered, err)
	}
	filtered, err = clientAPI.ListPanes("", "wl_no-match")
	if err != nil || len(filtered) != 0 {
		t.Fatalf("worklane filter=%+v err=%v", filtered, err)
	}
	if _, err := clientAPI.GetPane("owner-only"); err == nil {
		t.Fatal("expected scoped missing pane")
	}
	if err := clientAPI.DeletePane("owner-only"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetPane("", "owner-only"); err != nil {
		t.Fatalf("client deleted foreign origin: %v", err)
	}
	if err := clientAPI.DeletePane("shared"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetPane("", "shared"); err != nil {
		t.Fatalf("client deleted another origin: %v", err)
	}
	unauth := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/state/panes/shared", nil)
	req.Host = "127.0.0.1"
	srv.Handler().ServeHTTP(unauth, req)
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned request status=%d", unauth.Code)
	}
	sessions := httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/sessions", nil)
	req.Host = "127.0.0.1"
	srv.Handler().ServeHTTP(sessions, req)
	if strings.Contains(sessions.Body.String(), ownerPaneToken) || strings.Contains(sessions.Body.String(), clientPaneToken) {
		t.Fatalf("pane token leaked in sessions: %s", sessions.Body.String())
	}
	if !isClientAllowedRoute(http.MethodGet, "/state/panes") || !isClientAllowedRoute(http.MethodDelete, "/state/panes/shared") {
		t.Fatal("pane client routes not allowed")
	}
	if isClientAllowedRoute(http.MethodGet, "/state/panes-other") {
		t.Fatal("allowed unrelated route")
	}
}
