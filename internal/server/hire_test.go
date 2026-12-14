package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hire"
	"github.com/alexpalyan/agent-office/internal/state"
)

type testHireService struct {
	started hire.Started
	request hire.Request
	called  bool
}

func (h *testHireService) Options(context.Context) hire.Options { return hire.Options{Available: true} }
func (h *testHireService) Start(_ context.Context, request hire.Request) (hire.Started, error) {
	h.called = true
	h.request = request
	return h.started, nil
}
func (*testHireService) Acknowledge(hire.Ready) bool { return false }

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

	good := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"claude","model":"default","role":"developer","task":"hello"}`))
	good.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	goodRec := httptest.NewRecorder()
	handler.ServeHTTP(goodRec, good)
	if goodRec.Code != http.StatusOK || !fake.called || fake.request.Task != "hello" {
		t.Fatalf("hire response = %d, request = %#v", goodRec.Code, fake.request)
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
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"codex","model":"not-listed","role":"developer","task":""}`))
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
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hire", strings.NewReader(`{"agent":"claude","model":"opus","effort":"unlisted","role":"developer","task":""}`))
	req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"unknown-effort"`) {
		t.Fatalf("unlisted effort response = %d %s", rec.Code, rec.Body.String())
	}
}
