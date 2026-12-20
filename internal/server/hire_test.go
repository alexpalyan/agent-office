package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alexpalyan/agent-office/internal/agentbin"
	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hire"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

type testHireService struct {
	started    hire.Started
	request    hire.Request
	called     bool
	startErr   error
	hired      map[string]bool
	dismissErr error
}

func (h *testHireService) Options(context.Context) hire.Options {
	return hire.Options{Available: true, WorklaneID: "wl_01234567-89ab-cdef-0123-456789abcdef"}
}
func (h *testHireService) Start(_ context.Context, request hire.Request) (hire.Started, error) {
	h.called = true
	h.request = request
	return h.started, h.startErr
}
func (*testHireService) Acknowledge(hire.Ready) bool                    { return false }
func (h *testHireService) HiredSessions() map[string]bool               { return h.hired }
func (h *testHireService) IsOfficeHiredSession(id string) bool          { return h.hired[id] }
func (h *testHireService) DismissSession(context.Context, string) error { return h.dismissErr }

func TestHireRoutesRequireAuthAndStrictRequest(t *testing.T) {
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	fake := &testHireService{started: hire.Started{LaunchID: strings.Repeat("a", 32), PaneID: "pn_01234567-89ab-cdef-0123-456789abcdef", WorklaneID: "wl_01234567-89ab-cdef-0123-456789abcdef"}}
	office := state.NewOffice(120, nil, nil, nil)
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334}, fstest.MapFS{"index.html": {Data: []byte("ok")}}, Options{Tokens: tokens, Office: office, Hire: fake})
	handler := srv.Handler()

	get := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3334/hire/options", nil)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, get)
	if getRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated options = %d, want 401", getRec.Code)
	}
	get.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	getRec = httptest.NewRecorder()
	handler.ServeHTTP(getRec, get)
	if getRec.Code != http.StatusOK {
		t.Fatalf("authenticated options = %d, want 200", getRec.Code)
	}

	bad := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"claude","model":"default","role":"developer","task":"hello","command":"whoami"}`))
	bad.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	badRec := httptest.NewRecorder()
	handler.ServeHTTP(badRec, bad)
	if badRec.Code != http.StatusBadRequest || fake.called {
		t.Fatalf("unknown field response = %d, called = %v", badRec.Code, fake.called)
	}
	missingLane := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"claude","model":"default","role":"developer","task":"hello"}`))
	missingLane.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	missingLaneRec := httptest.NewRecorder()
	handler.ServeHTTP(missingLaneRec, missingLane)
	if missingLaneRec.Code != http.StatusBadRequest || fake.called {
		t.Fatalf("hire without worklaneId = %d, called = %v", missingLaneRec.Code, fake.called)
	}

	good := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"claude","model":"default","role":"developer","task":"hello","worklaneId":"wl_01234567-89ab-cdef-0123-456789abcdef"}`))
	good.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	goodRec := httptest.NewRecorder()
	handler.ServeHTTP(goodRec, good)
	if goodRec.Code != http.StatusOK || !fake.called || fake.request.Task != "hello" {
		t.Fatalf("hire response = %d, request = %#v", goodRec.Code, fake.request)
	}
}

func TestPostHireMapsInvalidAgentBinToAgentUnavailableStatus(t *testing.T) {
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	binErr := &agentbin.InvalidError{Agent: "codex", Variable: "AGENT_OFFICE_CODEX_BIN", Path: "/bad/codex", Problem: "file is unavailable"}
	fake := &testHireService{startErr: binErr}
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334}, fstest.MapFS{"index.html": {Data: []byte("ok")}}, Options{Tokens: tokens, Office: state.NewOffice(120, nil, nil, nil), Hire: fake})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"codex","model":"default","role":"developer","task":"hello","worklaneId":"wl_01234567-89ab-cdef-0123-456789abcdef"}`))
	req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d, want %d", rec.Code, http.StatusConflict)
	}
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["reason"] != "invalid-agent-bin" || payload["detail"] != binErr.Error() {
		t.Fatalf("payload=%#v", payload)
	}
}

func TestHireDismissRequiresKnownOfficeHiredSessionAndMapsBusy(t *testing.T) {
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	office := state.NewOffice(120, nil, nil, nil)
	office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "local-test"})
	fake := &testHireService{hired: map[string]bool{}}
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334}, fstest.MapFS{"index.html": {Data: []byte("ok")}}, Options{Tokens: tokens, Office: office, Hire: fake})
	request := func(body string, token bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire/dismiss", strings.NewReader(body))
		if token {
			req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	if got := request(`{"sessionId":"missing"}`, true).Code; got != http.StatusNotFound {
		t.Fatalf("unknown session status %d", got)
	}
	if got := request(`{"sessionId":"local-test"}`, true).Code; got != http.StatusForbidden {
		t.Fatalf("non-hired session status %d", got)
	}
	fake.hired["local-test"] = true
	fake.dismissErr = errors.New("agent-busy")
	if got := request(`{"sessionId":"local-test"}`, true).Code; got != http.StatusConflict {
		t.Fatalf("busy session status %d", got)
	}
	if got := request(`{"sessionId":"local-test"}`, false).Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status %d", got)
	}
}

func TestPostHireRejectsModelOutsidePublishedList(t *testing.T) {
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	hireService := hire.NewService(t.TempDir(), "/bin/agent-office", 3434, hire.Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Focus: func(context.Context) (hire.Focus, error) {
			t.Fatal("focus lookup ran for an unlisted model")
			return hire.Focus{}, nil
		},
		CodexModels: func() ([]hire.Model, error) {
			return []hire.Model{{ID: "default", Name: "Default"}, {ID: "listed", Name: "Listed"}}, nil
		},
		AgyModels: func(context.Context) ([]hire.Model, error) {
			return []hire.Model{{ID: "default", Name: "Default"}, {ID: "agy-one", Name: "AGY One"}}, nil
		},
	})
	office := state.NewOffice(120, nil, nil, nil)
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334}, fstest.MapFS{"index.html": {Data: []byte("ok")}}, Options{Tokens: tokens, Office: office, Hire: hireService})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"codex","model":"not-listed","role":"developer","task":"","worklaneId":"wl_01234567-89ab-cdef-0123-456789abcdef"}`))
	req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"unknown-model"`) {
		t.Fatalf("unlisted model response = %d %s", rec.Code, rec.Body.String())
	}
}

func TestPostHireRejectsEffortOutsidePublishedList(t *testing.T) {
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	hireService := hire.NewService(t.TempDir(), "/bin/agent-office", 3434, hire.Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Focus: func(context.Context) (hire.Focus, error) {
			t.Fatal("focus lookup ran for invalid effort")
			return hire.Focus{}, nil
		},
		CodexModels: func() ([]hire.Model, error) { return []hire.Model{{ID: "default", Name: "Default"}}, nil },
		AgyModels: func(context.Context) ([]hire.Model, error) {
			return []hire.Model{{ID: "default", Name: "Default"}}, nil
		},
	})
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334}, fstest.MapFS{"index.html": {Data: []byte("ok")}}, Options{Tokens: tokens, Office: state.NewOffice(120, nil, nil, nil), Hire: hireService})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"claude","model":"opus","effort":"unlisted","role":"developer","task":"","worklaneId":"wl_01234567-89ab-cdef-0123-456789abcdef"}`))
	req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"unknown-effort"`) {
		t.Fatalf("unlisted effort response = %d %s", rec.Code, rec.Body.String())
	}
}

func TestPostHireRejectsUnlistedWorklane(t *testing.T) {
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	fake := &testHireService{}
	catalog := zentty.NewWorklaneCatalog(t.TempDir(), func(string) (string, error) { return "", errors.New("no cli") })
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334}, fstest.MapFS{"index.html": {Data: []byte("ok")}}, Options{Tokens: tokens, Office: state.NewOffice(120, nil, nil, nil), Hire: fake, Worklanes: catalog})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"claude","model":"default","role":"developer","task":"hello","worklaneId":"wl_01234567-89ab-cdef-0123-456789abcdef"}`))
	req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || fake.called || !strings.Contains(rec.Body.String(), `"reason":"worklane-closed"`) {
		t.Fatalf("unlisted Worklane response = %d %s; called=%v", rec.Code, rec.Body.String(), fake.called)
	}
}

func TestGetSessionsHidesWorklaneFromReadOnlyClient(t *testing.T) {
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	office := state.NewOffice(120, nil, nil, nil)
	if _, msg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "local-session"}); msg != "" {
		t.Fatal(msg)
	}
	office.SetSessionWorklaneIDs(map[string]string{"local-session": "wl_01234567-89ab-cdef-0123-456789abcdef"})
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334}, fstest.MapFS{"index.html": {Data: []byte("ok")}}, Options{Tokens: tokens, Office: office})
	readOnly := httptest.NewRecorder()
	srv.Handler().ServeHTTP(readOnly, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3334/sessions", nil))
	if strings.Contains(readOnly.Body.String(), "worklaneId") {
		t.Fatalf("read-only sessions leaked Worklane: %s", readOnly.Body.String())
	}
	trustedReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3334/sessions", nil)
	trustedReq.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	trusted := httptest.NewRecorder()
	srv.Handler().ServeHTTP(trusted, trustedReq)
	if trusted.Code != http.StatusOK || !strings.Contains(trusted.Body.String(), "wl_01234567-89ab-cdef-0123-456789abcdef") {
		t.Fatalf("trusted sessions missed Worklane: %d %s", trusted.Code, trusted.Body.String())
	}
}
