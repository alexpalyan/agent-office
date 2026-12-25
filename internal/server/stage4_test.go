package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/web"
	"github.com/coder/websocket"
)

func TestStage4AuthMatrixPermissionsChatAndSettings(t *testing.T) {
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
	pq, stateDB := newStagePromptQueue(t, home)
	office.ConfigureStorage(home, nil, db, pq)

	rt := config.Runtime{Host: "127.0.0.1", Port: 3334, UIPort: 3333, HomeDir: home}
	srv := New(rt, nil, Options{Tokens: tokens, Office: office, Hub: hub, StateDB: stateDB})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doReq := func(method, path, token, body string) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != "" {
			rdr = bytes.NewReader([]byte(body))
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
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
		return resp
	}

	// 1. Seed a hooked Claude session and an answerable permission request.
	resp := doReq(http.MethodPost, "/event", tokens.OfficeToken, `{"type":"session_started","sessionId":"sess-4","project":"demo","source":"startup"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("session_started = %d", resp.StatusCode)
	}

	permNonce := "0123456789abcdef0123456789abcdef"
	resp = doReq(http.MethodPost, "/event", tokens.OfficeToken, `{"type":"session_needs_you","sessionId":"sess-4","kind":"permission","answerable":true,"toolName":"Bash","summary":"Run ls","detail":"ls -la","suggestions":["Bash(ls)"],"callKey":"ck1","nonce":"`+permNonce+`"}`)
	var permOpen map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&permOpen)
	_ = resp.Body.Close()
	permID, _ := permOpen["permissionId"].(string)
	if permID == "" {
		t.Fatalf("expected permissionId from /event, got %+v", permOpen)
	}

	// 2. GET /permissions: open, but redacted without token; full with UI/Office token.
	resp = doReq(http.MethodGet, "/permissions", "", "")
	var permsAnon map[string][]map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&permsAnon)
	_ = resp.Body.Close()
	sugg, ok := permsAnon["permissions"][0]["suggestions"].([]any)
	if len(permsAnon["permissions"]) != 1 || permsAnon["permissions"][0]["detail"] != "" || !ok || len(sugg) != 0 {
		t.Fatalf("GET /permissions leaked detail/suggestions without token: %+v", permsAnon)
	}

	resp = doReq(http.MethodGet, "/permissions", tokens.UIToken, "")
	var permsAuth map[string][]map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&permsAuth)
	_ = resp.Body.Close()
	if permsAuth["permissions"][0]["detail"] != "ls -la" {
		t.Fatalf("GET /permissions with UI token missing detail: %+v", permsAuth)
	}

	// 3. /ws snapshot pendingPermissions redacted when untrusted, full when trusted.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	roConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{Subprotocols: []string{"agent-office"}})
	if err != nil {
		t.Fatal(err)
	}
	defer roConn.CloseNow()
	_, _, _ = roConn.Read(ctx) // auth
	_, roSnap, _ := roConn.Read(ctx)
	if strings.Contains(string(roSnap), "ls -la") {
		t.Fatalf("untrusted /ws snapshot leaked permission detail: %s", roSnap)
	}

	trConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{Subprotocols: []string{"agent-office", "agent-office.token." + tokens.OfficeToken}})
	if err != nil {
		t.Fatal(err)
	}
	defer trConn.CloseNow()
	_, _, _ = trConn.Read(ctx) // auth
	_, trSnap, _ := trConn.Read(ctx)
	if !strings.Contains(string(trSnap), "ls -la") {
		t.Fatalf("trusted /ws snapshot missing permission detail: %s", trSnap)
	}

	// 4. POST /permission/:id (requireUi): no token -> 401; UI token -> 200.
	resp = doReq(http.MethodPost, "/permission/"+permID, "", `{"decision":"allow"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("POST /permission without token = %d, want 401", resp.StatusCode)
	}
	resp = doReq(http.MethodPost, "/permission/"+permID, tokens.UIToken, `{"decision":"allow"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("POST /permission with UI token = %d, want 200", resp.StatusCode)
	}

	// 5. GET /permission/:id (requireToken): no token -> 401; UI token -> 401; Office token -> 200 + PermissionProof.
	for _, tok := range []string{"", tokens.UIToken} {
		resp = doReq(http.MethodGet, "/permission/"+permID+"?wait=0", tok, "")
		_ = resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("GET /permission with tok=%q = %d, want 401", tok, resp.StatusCode)
		}
	}
	resp = doReq(http.MethodGet, "/permission/"+permID+"?wait=0", tokens.OfficeToken, "")
	var permPoll map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&permPoll)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || permPoll["decision"] != "allow" || permPoll["proof"] != tokens.PermissionProof(permNonce, permID, "allow") {
		t.Fatalf("GET /permission with OfficeToken unexpected: status=%d body=%+v", resp.StatusCode, permPoll)
	}

	// 6. POST /chat @mention -> requires UI/Office token; claim delivers once with office-prompt proof.
	resp = doReq(http.MethodPost, "/chat", "", `{"sender":"Boss","text":"@claude-demo-se run build"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("POST /chat @mention without token = %d, want 401", resp.StatusCode)
	}
	resp = doReq(http.MethodPost, "/chat", tokens.UIToken, `{"sender":"Boss","text":"@claude-demo-se run build"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("POST /chat @mention with UI token = %d, want 200", resp.StatusCode)
	}

	// Claim via Stop event
	claimNonce := "abcdef0123456789abcdef0123456789"
	resp = doReq(http.MethodPost, "/event", tokens.OfficeToken, `{"type":"session_turn_end","sessionId":"sess-4","claim":true,"nonce":"`+claimNonce+`"}`)
	var claimResp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&claimResp)
	_ = resp.Body.Close()
	pObj, _ := claimResp["prompt"].(map[string]any)
	if pObj == nil || pObj["text"] != "run build" {
		t.Fatalf("expected claimed prompt, got %+v", claimResp)
	}
	mac := hmac.New(sha256.New, []byte(tokens.OfficeToken))
	mac.Write([]byte("office-prompt\n" + claimNonce + "\n" + pObj["id"].(string) + "\nrun build"))
	if pObj["proof"] != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("prompt proof mismatch")
	}

	// Second claim must return no prompt (delivered once).
	resp = doReq(http.MethodPost, "/event", tokens.OfficeToken, `{"type":"session_turn_end","sessionId":"sess-4","claim":true,"nonce":"`+claimNonce+`"}`)
	var claimResp2 map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&claimResp2)
	_ = resp.Body.Close()
	if claimResp2["prompt"] != nil {
		t.Fatalf("expected prompt to be delivered only once, got %+v", claimResp2)
	}

	// 7. GET /chat: open, but prompt/reply/thought hidden without OfficeToken.
	resp = doReq(http.MethodGet, "/chat", "", "")
	var chatAnon map[string][]map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&chatAnon)
	_ = resp.Body.Close()
	for _, m := range chatAnon["messages"] {
		if m["msg_type"] == "prompt" {
			t.Fatalf("GET /chat without token leaked prompt row: %+v", m)
		}
	}
	resp = doReq(http.MethodGet, "/chat", tokens.OfficeToken, "")
	var chatAuth map[string][]map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&chatAuth)
	_ = resp.Body.Close()
	if len(chatAuth["messages"]) == 0 {
		t.Fatalf("GET /chat with OfficeToken should return transcript prompt row")
	}

	// 8. Token-guarded chat routes: requireToken (401 without or with UI token, 200 with OfficeToken).
	tokenRoutes := [][2]string{
		{"/chat/reply", `{"sender":"Dev","text":"done"}`},
		{"/chat/inbox/read", `{"agentId":"Dev"}`},
		{"/chat/seen", `{"messageId":1}`},
		{"/chat/react", `{"messageId":1,"emoji":"👍"}`},
		{"/chat/video-mode", `{"enabled":true}`},
	}
	for _, tr := range tokenRoutes {
		for _, badTok := range []string{"", tokens.UIToken} {
			resp = doReq(http.MethodPost, tr[0], badTok, tr[1])
			_ = resp.Body.Close()
			if resp.StatusCode != 401 {
				t.Fatalf("POST %s with tok=%q = %d, want 401", tr[0], badTok, resp.StatusCode)
			}
		}
		resp = doReq(http.MethodPost, tr[0], tokens.OfficeToken, tr[1])
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("POST %s with OfficeToken = %d, want 200", tr[0], resp.StatusCode)
		}
	}

	// 9. POST /chat/typing: open -> 200.
	resp = doReq(http.MethodPost, "/chat/typing", "", `{"sender":"Dev"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("POST /chat/typing = %d, want 200", resp.StatusCode)
	}

	// 10. POST /settings (requireUi): no token -> 401; UI token -> 200.
	resp = doReq(http.MethodPost, "/settings", "", `{"logPrompts":"full"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("POST /settings without token = %d, want 401", resp.StatusCode)
	}
	resp = doReq(http.MethodPost, "/settings", tokens.UIToken, `{"logPrompts":"full"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("POST /settings with UI token = %d, want 200", resp.StatusCode)
	}
}

func newStagePromptQueue(t *testing.T, home string) (*chat.PromptQueue, *statedb.DB) {
	t.Helper()
	db, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return chat.NewPromptQueue(db), db
}

func stagePromptList(t *testing.T, queue *chat.PromptQueue, sessionID string) []chat.QueuedPrompt {
	t.Helper()
	items, err := queue.List(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return items
}
