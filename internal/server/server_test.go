package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/web"
	"github.com/coder/websocket"
)

func TestHealthAndConfig(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, config.ConfigFileName)
	if err := os.WriteFile(cfgPath, []byte(`{"boss":{"name":"Alex","sprite":"Me-2"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	rt := config.Runtime{
		Host:      "127.0.0.1",
		Port:      3334,
		UIPort:    3333,
		ConfigDir: tmpDir,
	}
	memFS := fstest.MapFS{
		"index.html": {Data: []byte("<html>ok</html>")},
	}
	srv := New(rt, memFS)
	h := srv.Handler()

	// /health
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3334/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/health status = %d, want 200", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health["status"] != "ok" || health["uiAvailable"] != true {
		t.Fatalf("unexpected /health payload: %+v", health)
	}

	// /config
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3334/config", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/config status = %d, want 200", rec.Code)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	boss, _ := cfg["boss"].(map[string]any)
	if boss["name"] != "Alex" || boss["sprite"] != "Me-2" {
		t.Fatalf("unexpected boss in /config: %+v", boss)
	}

	// Forbidden host (DNS rebinding guard)
	req = httptest.NewRequest(http.MethodGet, "http://evil.example:3334/health", nil)
	req.Host = "evil.example:3334"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("evil host status = %d, want 421", rec.Code)
	}

	// Forbidden origin
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3334/health", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("evil origin status = %d, want 403", rec.Code)
	}
}

func TestStage3EventPipelineAndWebSocket(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	db, err := chat.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	recap, err := state.NewRecap(db.Raw())
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub()
	i18nStore := i18n.NewStore(web.Locales, "locales")
	office := state.NewOffice(120, i18nStore, recap, hub.Broadcast)
	office.Health = state.NewHealth("1.3.0-go", true, func() (int, int, int) {
		a, s := office.Counts()
		return a, hub.Count(), s
	}, hub.Broadcast)

	rt := config.Runtime{Host: "127.0.0.1", Port: 3334, UIPort: 3333, HomeDir: home}
	srv := New(rt, nil, Options{Tokens: tokens, Office: office, Hub: hub})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. /event requires token
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/event", bytes.NewReader([]byte(`{"type":"session_started","sessionId":"s1"}`)))
	req.Host = "127.0.0.1:3334"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthed /event = %d, want 401", resp.StatusCode)
	}

	// 2. Authed /event + /signal
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/event", bytes.NewReader([]byte(`{"type":"session_prompt","sessionId":"s1","text":"secret prompt"}`)))
	req.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("authed /event failed: %v, status=%v", err, resp)
	}
	_ = resp.Body.Close()

	// Inspect activity follows the same privacy boundary as main.lastPrompt/lastReply.
	for _, payload := range []string{
		`{"type":"session_turn_end","sessionId":"s1","text":"secret reply"}`,
		`{"type":"agent_working","sessionId":"s1","status":"running: printf hello","tool":"Bash"}`,
	} {
		req, _ = http.NewRequest(http.MethodPost, ts.URL+"/event", bytes.NewReader([]byte(payload)))
		req.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
		resp, err = http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("authed event failed: %v, status=%v", err, resp)
		}
		_ = resp.Body.Close()
	}

	readMainActivity := func(token string) []state.ActivityEntry {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/agents/main:s1", nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /agents/main:s1 = %d", resp.StatusCode)
		}
		var body struct {
			Activity []state.ActivityEntry `json:"activity"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body.Activity
	}

	assertActivityText := func(activity []state.ActivityEntry, prompt, reply, status string) {
		t.Helper()
		foundPrompt, foundReply, foundStatus := false, false, false
		for _, item := range activity {
			switch item.Kind {
			case "prompt":
				foundPrompt = item.Text == prompt
			case "reply":
				foundReply = item.Text == reply
			case "status":
				if item.Tool == "Bash" && item.Text == status {
					foundStatus = true
				}
			}
		}
		if !foundPrompt || !foundReply || !foundStatus {
			t.Fatalf("unexpected activity text (prompt=%t reply=%t status=%t): %+v", foundPrompt, foundReply, foundStatus, activity)
		}
	}
	assertActivityText(readMainActivity(""), "", "", "")
	assertActivityText(readMainActivity(tokens.OfficeToken), "secret prompt", "secret reply", "running: printf hello")

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/signal", bytes.NewReader([]byte(`{"kind":"deploy_fail","target":"prod","error":"boom"}`)))
	req.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("authed /signal failed: %v", err)
	}
	_ = resp.Body.Close()

	// 3. Connect untrusted /ws client: must get auth trusted=false, snapshot without uiToken/lastPrompt
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	roConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{"agent-office"},
	})
	if err != nil {
		t.Fatalf("ws dial read-only: %v", err)
	}
	defer roConn.CloseNow()

	_, authBytes, err := roConn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(authBytes), `"trusted":false`) {
		t.Fatalf("expected trusted=false, got %s", authBytes)
	}
	_, snapBytes, err := roConn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(snapBytes), "uiToken") || strings.Contains(string(snapBytes), "secret prompt") {
		t.Fatalf("read-only snapshot leaked sensitive data: %s", snapBytes)
	}

	// 4. Connect trusted /ws client: must get trusted=true and uiToken
	trConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{"agent-office", "agent-office.token." + tokens.OfficeToken},
	})
	if err != nil {
		t.Fatalf("ws dial trusted: %v", err)
	}
	defer trConn.CloseNow()

	_, authBytes2, err := trConn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(authBytes2), `"trusted":true`) {
		t.Fatalf("expected trusted=true, got %s", authBytes2)
	}
	_, snapBytes2, err := trConn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(snapBytes2), tokens.UIToken) || !strings.Contains(string(snapBytes2), "secret prompt") {
		t.Fatalf("trusted snapshot missing uiToken or prompt: %s", snapBytes2)
	}

	// 5. Untrusted /ws client receiving session_prompt -> session_needs_you must not see prompt text
	for _, payload := range []string{
		`{"type":"session_prompt","sessionId":"s1","text":"TOP_SECRET_PROMPT"}`,
		`{"type":"session_needs_you","sessionId":"s1","kind":"permission","toolName":"Bash"}`,
	} {
		req, _ = http.NewRequest(http.MethodPost, ts.URL+"/event", bytes.NewReader([]byte(payload)))
		req.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
		resp, err = http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("event failed: %v", err)
		}
		_ = resp.Body.Close()
	}

	for i := 0; i < 2; i++ {
		_, evBytes, err := roConn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(evBytes), "TOP_SECRET_PROMPT") {
			t.Fatalf("untrusted /ws client received prompt text: %s", evBytes)
		}
		// Drain matching frame on trusted conn.
		_, _, _ = trConn.Read(ctx)
	}

	// 6. Furniture interaction broadcast
	if err := roConn.Write(ctx, websocket.MessageText, []byte(`{"type":"interact","item":"coffee"}`)); err != nil {
		t.Fatal(err)
	}
	_, interBytes, err := trConn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(interBytes), `"type":"office_interaction"`) || !strings.Contains(string(interBytes), `"item":"coffee"`) {
		t.Fatalf("expected office_interaction broadcast, got %s", interBytes)
	}
}
