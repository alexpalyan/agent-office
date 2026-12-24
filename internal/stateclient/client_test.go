package stateclient

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/statedb"
)

func TestSignedPaneCalls(t *testing.T) {
	token := "test-secret"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Office-Signature") != hook.SignBytes(token, r.Method, r.URL.RequestURI(), r.Header.Get("X-Office-Timestamp"), body) {
			http.Error(w, "bad signature", 401)
			return
		}
		switch r.Method {
		case http.MethodPost:
			var p statedb.Pane
			if e := json.Unmarshal(body, &p); e != nil {
				http.Error(w, e.Error(), 400)
				return
			}
			w.WriteHeader(204)
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(statedb.Pane{SessionID: "s", Token: "pane-secret"})
		case http.MethodDelete:
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: token, Timeout: time.Second}
	if e := c.PutPane(statedb.Pane{SessionID: "s"}); e != nil {
		t.Fatal(e)
	}
	p, e := c.GetPane("s")
	if e != nil || p.Token != "pane-secret" {
		t.Fatalf("pane=%+v err=%v", p, e)
	}
	if e = c.DeletePane("s"); e != nil {
		t.Fatal(e)
	}
}

func TestUnavailableAndAPIReason(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	target := closed.URL
	closed.Close()
	c := &Client{BaseURL: target, Timeout: time.Second}
	if e := c.DeletePane("x"); e != ErrServerUnavailable {
		t.Fatalf("closed port error=%v", e)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"reason":"forbidden-origin"}`))
	}))
	defer srv.Close()
	c.BaseURL = srv.URL
	e := c.DeletePane("x")
	if e == nil || e.Error() != "forbidden-origin" {
		t.Fatalf("API error=%v", e)
	}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"reason":"state-conflict"}`))
	})
	e = c.DeletePane("x")
	if e == nil || e.Error() != "state-conflict" {
		t.Fatalf("conflict error=%v", e)
	}
}

func TestTimeoutIsServerUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Timeout: 10 * time.Millisecond}
	if e := c.DeletePane("x"); e != ErrServerUnavailable {
		t.Fatalf("timeout error=%v", e)
	}
}
