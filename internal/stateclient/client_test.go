package stateclient

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/config"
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
	c := testClient(srv.URL, token, time.Second)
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

func TestSignedHiredRuntimeCall(t *testing.T) {
	token := "test-secret"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodGet || r.URL.Path != "/state/hired/pane/runtime" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Office-Signature") != hook.SignBytes(token, r.Method, r.URL.RequestURI(), r.Header.Get("X-Office-Timestamp"), body) {
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"hired":{"paneId":"pane","agent":"claude"},"session":{"state":"idle","lastStatus":"interrupted from the office","lastPromptAt":100,"lastInterruptedAt":200}}`))
	}))
	defer srv.Close()
	runtime, err := testClient(srv.URL, token, time.Second).GetHiredRuntime("pane")
	if err != nil || runtime.Hired.PaneID != "pane" || runtime.Session == nil || runtime.Session.LastInterruptedAt <= runtime.Session.LastPromptAt {
		t.Fatalf("runtime=%+v err=%v", runtime, err)
	}
}

func TestUnavailableAndAPIReason(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	target := closed.URL
	closed.Close()
	c := testClient(target, "token", time.Second)
	if e := c.DeletePane("x"); e != ErrServerUnavailable {
		t.Fatalf("closed port error=%v", e)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"reason":"forbidden-origin"}`))
	}))
	defer srv.Close()
	c.hookClient.BaseURL = srv.URL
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
	c := testClient(srv.URL, "token", 10*time.Millisecond)
	if e := c.DeletePane("x"); e != ErrServerUnavailable {
		t.Fatalf("timeout error=%v", e)
	}
}

func testClient(baseURL, token string, timeout time.Duration) *Client {
	return &Client{hookClient: &hook.Client{BaseURL: baseURL, Token: token, Now: time.Now}, Timeout: timeout}
}

func TestNewUsesConfiguredNonstandardPort(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		token := strings.Repeat("a", 64)
		if r.Header.Get("X-Office-Signature") != hook.SignBytes(token, r.Method, r.URL.RequestURI(), r.Header.Get("X-Office-Timestamp"), body) {
			http.Error(w, "bad signature", 401)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()
	if port == config.DefaultPort {
		t.Fatal("test listener unexpectedly uses default port")
	}
	home := t.TempDir()
	if err := auth.WriteSecretFile(filepath.Join(home, auth.AuthTokenFile), strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_PORT", strconv.Itoa(port))
	c, err := New(home, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.DeletePane("session"); err != nil {
		t.Fatalf("request to configured port failed: %v", err)
	}
}
