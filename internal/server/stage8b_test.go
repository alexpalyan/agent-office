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
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/authdb"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/companion"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/perms"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/transcript"
	"github.com/alexpalyan/agent-office/internal/zentty"
	"github.com/alexpalyan/agent-office/web"
	"github.com/coder/websocket"
)

func TestStage8bPairingPermissionsIsolationProofAndRevoke(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	stateDB, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	clients, err := authdb.NewClientStore(stateDB)
	if err != nil {
		t.Fatal(err)
	}
	chatDB, err := chat.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	defer chatDB.Close()
	pq, _ := newStagePromptQueue(t, home)
	i18nStore := i18n.NewStore(web.Locales, "locales")
	office := state.NewOffice(120, i18nStore, nil, nil)
	if err := office.Status.BindUsageDB(stateDB); err != nil {
		t.Fatal(err)
	}
	office.ConfigureStorage(home, nil, chatDB, pq)

	rt := config.Runtime{Host: "127.0.0.1", Port: 3334, UIPort: 3333, HomeDir: home}
	srv := New(rt, nil, Options{Tokens: tokens, Clients: clients, Office: office, StateDB: stateDB})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doReq := func(method, path, key, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Pair & Join flow -> pair status shows joined client name.
	resp := doReq(http.MethodPost, "/clients/pair", tokens.OfficeToken, `{"name":"work"}`)
	var pairOut struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Code string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&pairOut)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || pairOut.Code == "" || pairOut.Name != "work" {
		t.Fatalf("pair failed: status=%d body=%+v", resp.StatusCode, pairOut)
	}

	resp = doReq(http.MethodPost, "/clients/join", "", `{"code":"`+pairOut.Code+`"}`)
	var joinOut struct {
		Name string `json:"name"`
		Key  string `json:"key"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&joinOut)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || joinOut.Name != "work" || len(joinOut.Key) != 64 {
		t.Fatalf("join failed: status=%d body=%+v", resp.StatusCode, joinOut)
	}
	workKey := joinOut.Key

	resp = doReq(http.MethodGet, "/clients/pair/"+pairOut.ID+"?wait=0", tokens.OfficeToken, "")
	var pairPoll auth.PairingRecord
	_ = json.NewDecoder(resp.Body).Decode(&pairPoll)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || pairPoll.Status != "joined" || pairPoll.Name != "work" {
		t.Fatalf("pair status after join = (%d, %+v)", resp.StatusCode, pairPoll)
	}

	// Pair a second client "other" for cross-client isolation tests.
	resp = doReq(http.MethodPost, "/clients/pair", tokens.OfficeToken, `{"name":"other"}`)
	var pairOther struct{ Code string }
	_ = json.NewDecoder(resp.Body).Decode(&pairOther)
	_ = resp.Body.Close()
	resp = doReq(http.MethodPost, "/clients/join", "", `{"code":"`+pairOther.Code+`"}`)
	var joinOther struct{ Key string }
	_ = json.NewDecoder(resp.Body).Decode(&joinOther)
	_ = resp.Body.Close()
	otherKey := joinOther.Key

	// 2. Route permission matrix for client key:
	// Forbidden (403) routes:
	forbiddenMatrix := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/settings", ""},
		{http.MethodPost, "/settings", `{"logPrompts":"off"}`},
		{http.MethodPost, "/permission/perm-1", `{"decision":"allow"}`},
		{http.MethodGet, "/permissions", ""},
		{http.MethodGet, "/chat", ""},
		{http.MethodPost, "/chat", `{"sender":"work","text":"hello"}`},
		{http.MethodPost, "/chat", `{"sender":"work","text":"/clear"}`},
		{http.MethodPost, "/chat/reply", `{"sender":"s","text":"hi"}`},
		{http.MethodPost, "/chat/inbox/read", `{"sessionId":"s"}`},
		{http.MethodPost, "/chat/seen", `{"id":1}`},
		{http.MethodPost, "/chat/react", `{"id":1,"emoji":"👍"}`},
		{http.MethodPost, "/chat/video-mode", `{"paused":true}`},
		{http.MethodPost, "/chat/typing", `{"sender":"s"}`},
		{http.MethodPost, "/signal", `{"sessionId":"s","kind":"done"}`},
		{http.MethodGet, "/signals", ""},
		{http.MethodGet, "/sessions", ""},
		{http.MethodGet, "/agents", ""},
		{http.MethodGet, "/tasks", ""},
		{http.MethodGet, "/registry", ""},
		{http.MethodGet, "/recap", ""},
		{http.MethodGet, "/status", ""},
		{http.MethodPost, "/clients/pair", `{"name":"x"}`},
		{http.MethodGet, "/clients", ""},
		{http.MethodPost, "/clients/revoke", `{"name":"other"}`},
	}
	for _, tc := range forbiddenMatrix {
		r := doReq(tc.method, tc.path, workKey, tc.body)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("%s %s with client key = %d, want 403", tc.method, tc.path, r.StatusCode)
		}
	}

	// WS with client key must return 403 (never trusted / never leaks uiToken).
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	_, wsResp, wsErr := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{
		Subprotocols: []string{"agent-office", "agent-office.token." + workKey},
	})
	if wsErr == nil || wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("WS with client key: err=%v resp=%v, want 403", wsErr, wsResp)
	}

	// Allowed routes for client key: POST /event, POST /hook/*, POST /status, GET /permission/:id, claim.
	// 3. Isolation: server forces origin="work" and sessionId="work/<raw>" regardless of payload.
	resp = doReq(http.MethodPost, "/event", workKey, `{"type":"session_started","sessionId":"s1","origin":"spoofed","cwd":"/tmp/work-proj"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("client POST /event = %d, want 200", resp.StatusCode)
	}
	if _, ok := office.InspectAgent("main:work/s1", true); !ok {
		t.Fatalf("expected isolated session work/s1 to exist")
	}
	if _, ok := office.InspectAgent("main:s1", true); ok {
		t.Fatalf("client must not create unprefixed session s1")
	}

	resp = doReq(http.MethodPost, "/status", workKey, `{"type":"session_status","sessionId":"s1","origin":"spoofed","model":"claude","contextPercent":10}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("client POST /status = %d, want 200", resp.StatusCode)
	}

	resp = doReq(http.MethodPost, "/hook/codex?event=SessionStart", workKey, `{"session_id":"c1","cwd":"/tmp/work-codex"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("client POST /hook/codex = %d, want 200", resp.StatusCode)
	}
	if _, ok := office.InspectAgent("main:work/codex:c1", true); !ok {
		t.Fatalf("expected isolated codex session work/codex:c1")
	}

	// 4. Client proof for permissions & prompts, plus cross-client 404 isolation.
	// Create permission for main user and for "work" client.
	mainNonce := "11111111111111111111111111111111"
	workNonce := "22222222222222222222222222222222"
	resp = doReq(http.MethodPost, "/event", tokens.OfficeToken, `{"type":"session_needs_you","kind":"permission","answerable":true,"sessionId":"main-s","toolName":"Bash","nonce":"`+mainNonce+`"}`)
	var mainPermResp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&mainPermResp)
	_ = resp.Body.Close()
	mainPermID := mainPermResp["permissionId"].(string)

	resp = doReq(http.MethodPost, "/event", workKey, `{"type":"session_needs_you","kind":"permission","answerable":true,"sessionId":"s1","toolName":"Bash","nonce":"`+workNonce+`"}`)
	var workPermResp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&workPermResp)
	_ = resp.Body.Close()
	workPermID := workPermResp["permissionId"].(string)

	// Client "work" asking for main user's permission -> 404!
	resp = doReq(http.MethodGet, "/permission/"+mainPermID+"?wait=0", workKey, "")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("client reading main permission = %d, want 404", resp.StatusCode)
	}
	// Client "other" asking for "work" permission -> 404!
	resp = doReq(http.MethodGet, "/permission/"+workPermID+"?wait=0", otherKey, "")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("other client reading work permission = %d, want 404", resp.StatusCode)
	}

	// Human decides work's permission via OfficeToken -> GET /permission/{id} returns proof signed with workKey!
	resp = doReq(http.MethodPost, "/permission/"+workPermID, tokens.OfficeToken, `{"decision":"allow"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("decide permission = %d", resp.StatusCode)
	}
	resp = doReq(http.MethodGet, "/permission/"+workPermID+"?wait=0", workKey, "")
	var permPoll map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&permPoll)
	_ = resp.Body.Close()
	wantPermProof := auth.PermissionProofWithKey(workKey, workNonce, workPermID, "allow")
	if resp.StatusCode != 200 || permPoll["proof"] != wantPermProof {
		t.Fatalf("expected client-key permission proof %s, got status=%d body=%+v", wantPermProof, resp.StatusCode, permPoll)
	}

	// Queue prompt for main-s and work/s1. /prompt-claim scopes both identities
	// by auth: owner sees only unprefixed sessions, clients only their own prefix.
	if r := pq.Add("main-s", "secret main prompt", "Boss"); !r.OK {
		t.Fatal(r.Reason)
	}
	if r := pq.Add("work/s1", "work prompt from prompt-claim", "Boss"); !r.OK {
		t.Fatal(r.Reason)
	}
	claimReq := func(key, sessionID string) map[string]any {
		t.Helper()
		r := doReq(http.MethodPost, "/prompt-claim", key, `{"session_id":"`+sessionID+`","nonce":"33333333333333333333333333333333"}`)
		defer r.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		if r.StatusCode != http.StatusOK {
			t.Fatalf("/prompt-claim session %q = %d, body=%+v", sessionID, r.StatusCode, out)
		}
		return out
	}
	if got := claimReq(tokens.OfficeToken, "s1"); got["id"] != nil || got["interrupt"] != false {
		t.Fatalf("owner claimed client session: %+v", got)
	}
	if got := claimReq(workKey, "main-s"); got["id"] != nil || got["interrupt"] != false {
		t.Fatalf("client claimed owner session: %+v", got)
	}
	if len(stagePromptList(t, pq, "main-s")) != 1 {
		t.Fatal("client prompt-claim consumed owner prompt")
	}
	clientClaim := claimReq(workKey, "s1")
	if clientClaim["text"] != "work prompt from prompt-claim" {
		t.Fatalf("client did not claim its own prompt: %+v", clientClaim)
	}
	if !auth.VerifyPromptClaimProof(workKey, "33333333333333333333333333333333", "s1", clientClaim["id"].(string), clientClaim["text"].(string), false, clientClaim["proof"].(string)) {
		t.Fatal("client /prompt-claim proof was invalid")
	}
	if r := pq.Add("work/s1", "work prompt", "Boss"); !r.OK {
		t.Fatal(r.Reason)
	}
	resp = doReq(http.MethodPost, "/event", workKey, `{"type":"session_turn_end","sessionId":"main-s","claim":true,"nonce":"`+workNonce+`"}`)
	var spoofClaim map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&spoofClaim)
	_ = resp.Body.Close()
	if spoofClaim["prompt"] != nil {
		t.Fatalf("work client claimed main-s prompt: %+v", spoofClaim)
	}
	if len(stagePromptList(t, pq, "main-s")) != 1 {
		t.Fatalf("main-s prompt was consumed!")
	}

	resp = doReq(http.MethodPost, "/event", workKey, `{"type":"session_turn_end","sessionId":"s1","claim":true,"nonce":"`+workNonce+`"}`)
	var workClaim struct {
		Prompt *struct {
			ID    string `json:"id"`
			Text  string `json:"text"`
			Proof string `json:"proof"`
		} `json:"prompt"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&workClaim)
	_ = resp.Body.Close()
	if workClaim.Prompt == nil || workClaim.Prompt.Text != "work prompt" {
		t.Fatalf("expected work prompt, got %+v", workClaim)
	}
	wantPromptProof := auth.PromptProofWithKey(workKey, workNonce, workClaim.Prompt.ID, "work prompt")
	if workClaim.Prompt.Proof != wantPromptProof {
		t.Fatalf("expected client-key prompt proof %s, got %s", wantPromptProof, workClaim.Prompt.Proof)
	}

	// 5. Revoke immediately returns 401 on subsequent requests and closes any WS for that client.
	resp = doReq(http.MethodPost, "/clients/revoke", tokens.OfficeToken, `{"name":"work"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("revoke = %d, want 200", resp.StatusCode)
	}
	resp = doReq(http.MethodPost, "/event", workKey, `{"type":"session_turn_end","sessionId":"s1"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked client POST /event = %d, want 401", resp.StatusCode)
	}

	// Verify Hub.CloseByClient closes client WS connections.
	office.Status.Ingest(map[string]any{"type": "usage_report", "origin": "other", "agent": "claude", "family": "claude", "rateLimits": map[string]any{"fiveHour": float64(41)}})
	office.Status.Ingest(map[string]any{"type": "usage_report", "origin": "keep", "agent": "codex", "family": "codex", "rateLimits": map[string]any{"fiveHour": float64(12)}})
	monitor, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{Subprotocols: []string{"agent-office", "agent-office.token." + tokens.OfficeToken}})
	if err != nil {
		t.Fatalf("monitor ws dial: %v", err)
	}
	defer monitor.CloseNow()
	wsConn, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{Subprotocols: []string{"agent-office"}})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer wsConn.CloseNow()
	// Wait until hub registers connection, tag it with clientName="other", and revoke "other".
	deadline := time.Now().Add(time.Second)
	tagged := false
	for time.Now().Before(deadline) {
		srv.hub.mu.Lock()
		for c := range srv.hub.clients {
			if !c.trusted {
				c.clientName = "other"
				tagged = true
			}
		}
		srv.hub.mu.Unlock()
		if tagged {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tagged {
		t.Fatalf("ws client not registered in hub")
	}
	resp = doReq(http.MethodPost, "/clients/revoke", tokens.OfficeToken, `{"name":"other"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("revoke other = %d", resp.StatusCode)
	}
	if rows := office.Status.Summary().UsageLimits; len(rows) != 1 || rows[0].Origin != "keep" {
		t.Fatalf("revoke changed unrelated usage rows: %#v", rows)
	}
	reloadedStatus := state.NewStatusStore(nil)
	if err := reloadedStatus.BindUsageDB(stateDB); err != nil {
		t.Fatal(err)
	}
	if rows := reloadedStatus.Summary().UsageLimits; len(rows) != 1 || rows[0].Origin != "keep" {
		t.Fatalf("revoked usage rows persisted or unrelated row disappeared: %#v", rows)
	}
	readCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	removedEvent := false
	for !removedEvent {
		_, data, err := monitor.Read(readCtx)
		if err != nil {
			t.Fatalf("read revoke broadcast: %v", err)
		}
		var event map[string]any
		if json.Unmarshal(data, &event) == nil && event["type"] == "usage_limits_removed" && event["origin"] == "other" {
			removedEvent = true
		}
	}
	for {
		if _, _, err := wsConn.Read(readCtx); err != nil {
			break
		}
	}
	// Ensure perms package import is used cleanly (sanity check on Record type).
	_ = perms.DefaultWaitMs
}

func TestCodexPromptDeliveryFailureRequeuesAndSuccessClaims(t *testing.T) {
	for _, tc := range []struct {
		name       string
		script     string
		wantQueued bool
	}{
		{name: "success", script: "exit 0", wantQueued: false},
		{name: "failure", script: "exit 9", wantQueued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fake := filepath.Join(dir, "codex")
			if err := os.WriteFile(fake, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			home := t.TempDir()
			db, err := chat.OpenDB(home)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			pq, _ := newStagePromptQueue(t, home)
			office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
			office.ConfigureStorage(home, nil, db, pq)
			srv := New(config.Runtime{HomeDir: home}, nil, Options{Office: office})
			added := pq.Add("codex:thread-abc", "quoted \"prompt\"\nsecond line", "boss")
			if !added.OK {
				t.Fatal("could not queue test prompt")
			}
			srv.deliverPrompt(chat.MentionTarget{ID: "codex:thread-abc", Client: "codex"}, *added.Item)
			items := stagePromptList(t, pq, "codex:thread-abc")
			if gotQueued := len(items) != 0; gotQueued != tc.wantQueued {
				t.Fatalf("queue after delivery = %+v, wantQueued=%t", items, tc.wantQueued)
			}
			if tc.wantQueued && (items[0].ID != added.Item.ID || items[0].Text != added.Item.Text) {
				t.Fatalf("failed delivery did not restore original prompt first: %+v", items)
			}
			if !tc.wantQueued {
				return
			}
			msgs, err := db.GetMessages(chat.GetMessagesOptions{})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, msg := range msgs {
				if strings.Contains(msg.Text, "Immediate delivery") {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected immediate-delivery fallback system line, got %+v", msgs)
			}
		})
	}
}

func TestPromptQueueUnavailableSystemLineUsesActiveLocale(t *testing.T) {
	home := t.TempDir()
	db, err := chat.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	translations := i18n.NewStore(web.Locales, "locales")
	translations.SetLanguage("uk")
	office := state.NewOffice(120, translations, nil, nil)
	office.ConfigureStorage(home, nil, db, nil)
	srv := New(config.Runtime{HomeDir: home}, nil, Options{Office: office})
	srv.deliverPrompt(chat.MentionTarget{ID: "codex:queue-unavailable", Client: "codex"}, chat.QueuedPrompt{ID: "item-1", Text: "prompt"})
	messages, err := db.GetMessages(chat.GetMessagesOptions{Limit: 10})
	if err != nil || len(messages) != 1 || messages[0].Text != "⚠️ Черга промптів недоступна" {
		t.Fatalf("system messages = %+v err=%v, want Ukrainian unavailable message", messages, err)
	}
}

func TestNonCodexPromptRemainsQueuedForStop(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	db, err := chat.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pq, _ := newStagePromptQueue(t, home)
	store := i18n.NewStore(web.Locales, "locales")
	office := state.NewOffice(120, store, nil, nil)
	office.ConfigureStorage(home, nil, db, pq)
	if _, errMsg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "sessionabc", "title": "Session", "hooked": true}); errMsg != "" {
		t.Fatal(errMsg)
	}
	srv := New(config.Runtime{HomeDir: home}, nil, Options{Tokens: tokens, Office: office})
	req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader(`{"sender":"boss","text":"@session prompt for later"}`))
	req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	rr := httptest.NewRecorder()
	srv.handlePostChat(rr, req, []byte(`{"sender":"boss","text":"@session prompt for later"}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /chat = %d %s", rr.Code, rr.Body.String())
	}
	items := stagePromptList(t, pq, "sessionabc")
	if len(items) != 1 || items[0].Text != "prompt for later" {
		t.Fatalf("non-Codex prompt was not left queued for Stop: %+v", items)
	}
}

func TestCodexCompanionPromptRPCScopesAndCorrelates(t *testing.T) {
	h := NewCompanionHub()
	cc := &companionConn{origin: "work", send: make(chan []byte, 1)}
	h.conns["work"] = cc
	done := make(chan control.Result, 1)
	go func() {
		done <- h.DeliverPrompt(context.Background(), "work", "work/codex:thread", "codex", "secret text", false, state.SessionMain{})
	}()
	var request map[string]any
	select {
	case raw := <-cc.send:
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("no companion delivery request")
	}
	if request["type"] != "deliver_prompt" || request["sessionId"] != "codex:thread" || request["text"] != "secret text" {
		t.Fatalf("request = %#v", request)
	}
	h.deliverResult("work", request["requestId"].(string), control.Result{OK: true})
	select {
	case result := <-done:
		if !result.OK {
			t.Fatalf("delivery result = %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("delivery result did not resolve")
	}
	if got := h.DeliverPrompt(context.Background(), "work", "other/codex:thread", "codex", "x", false, state.SessionMain{}); got.OK || got.Reason != "bad-session" {
		t.Fatalf("foreign session result = %+v", got)
	}
}

func TestCodexAsyncQuestionsRPCReturnsOnlyStructuredQuestions(t *testing.T) {
	h := NewCompanionHub()
	cc := &companionConn{origin: "work", send: make(chan []byte, 1)}
	h.conns["work"] = cc
	done := make(chan []transcript.AsyncQuestion, 1)
	go func() {
		done <- h.RequestAsyncQuestions(context.Background(), "work", "work/codex:thread", "codex", "/client/.codex/sessions/rollout.jsonl", 1234)
	}()
	var request map[string]any
	select {
	case raw := <-cc.send:
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("no async-question request")
	}
	if request["type"] != "async_questions_request" || request["sessionId"] != "work/codex:thread" || request["transcriptPath"] != "/client/.codex/sessions/rollout.jsonl" || request["sinceAtMs"] != float64(1234) {
		t.Fatalf("request = %#v", request)
	}
	questions := []transcript.AsyncQuestion{{Question: "Which route?", Options: []string{"Local", "Remote"}}}
	h.deliverAsyncQuestions("work", request["requestId"].(string), "work/codex:thread", questions)
	select {
	case got := <-done:
		if len(got) != 1 || got[0].Question != "Which route?" || len(got[0].Options) != 2 {
			t.Fatalf("questions = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("async-question response did not resolve")
	}
	if got := h.RequestAsyncQuestions(context.Background(), "work", "other/codex:thread", "codex", "/bad", 0); got != nil {
		t.Fatalf("foreign session questions = %+v", got)
	}
}

func TestInterruptCompanionRPCScopesAndCorrelates(t *testing.T) {
	h := NewCompanionHub()
	cc := &companionConn{origin: "work", send: make(chan []byte, 1)}
	h.conns["work"] = cc
	done := make(chan control.Result, 1)
	go func() {
		done <- h.InterruptSession(context.Background(), "work", "work/codex:thread", "codex", state.SessionMain{})
	}()
	var request map[string]any
	select {
	case raw := <-cc.send:
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("interrupt request was not sent")
	}
	if request["type"] != "interrupt" || request["sessionId"] != "codex:thread" || request["tool"] != "codex" {
		t.Fatalf("request=%v", request)
	}
	if _, leaked := request["token"]; leaked {
		t.Fatalf("interrupt request leaked pane token: %v", request)
	}
	h.deliverResult("work", request["requestId"].(string), control.Result{OK: true, Reason: "already-idle"})
	select {
	case result := <-done:
		if !result.OK || result.Reason != "already-idle" {
			t.Fatalf("result=%+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("interrupt result was not correlated")
	}
}

func TestPromptDeliveryLocksArePerSession(t *testing.T) {
	srv := &Server{}
	unlockA := srv.lockPromptSession("session-a")

	otherSession := make(chan struct{})
	go func() {
		unlock := srv.lockPromptSession("session-b")
		close(otherSession)
		unlock()
	}()
	select {
	case <-otherSession:
	case <-time.After(time.Second):
		t.Fatal("delivery for session-b was blocked by session-a")
	}

	sameSession := make(chan struct{})
	go func() {
		unlock := srv.lockPromptSession("session-a")
		close(sameSession)
		unlock()
	}()
	select {
	case <-sameSession:
		t.Fatal("concurrent delivery for the same session was not serialized")
	case <-time.After(25 * time.Millisecond):
	}
	unlockA()
	select {
	case <-sameSession:
	case <-time.After(time.Second):
		t.Fatal("waiting delivery for session-a did not resume")
	}
}

func TestAntigravityPromptDispatchRequiresIdleControllablePane(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        string
		controllable  bool
		wantImmediate bool
	}{
		{name: "idle controllable", status: "idle", controllable: true, wantImmediate: true},
		{name: "running pane", status: "running", controllable: true},
		{name: "not controllable", status: "idle", controllable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("AGENT_OFFICE_HOME", home)
			db, err := chat.OpenDB(home)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			paneID := "pn_12345678-1234-1234-1234-123456789abc"
			paneToken := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			socket := filepath.Join(home, "ipc", "zentty.sock")
			cli := writeServerFakeZentty(t, home, tc.status)
			if err := writeTestPaneSource(home, zentty.PaneRecord{
				SessionID: "antigravity:conversation-1", Tool: "antigravity", PaneID: paneID,
				Token: paneToken, Socket: socket, WorklaneID: "wl_12345678-1234-1234-1234-123456789abc", CLI: cli,
			}); err != nil {
				t.Fatal(err)
			}
			pq, _ := newStagePromptQueue(t, home)
			office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
			office.ConfigureStorage(home, nil, db, pq)
			if tc.controllable {
				office.SetLocalControllableSessions(map[string]string{"antigravity:conversation-1": paneID})
			}
			if _, errMsg := office.IngestEvent(map[string]any{
				"type": "session_started", "sessionId": "antigravity:conversation-1", "client": "antigravity", "title": "agy-test", "cwd": "/tmp/agy-test",
			}); errMsg != "" {
				t.Fatal(errMsg)
			}
			tokens, err := auth.NewTokens()
			if err != nil {
				t.Fatal(err)
			}
			srv := New(config.Runtime{HomeDir: home}, nil, Options{Tokens: tokens, Office: office})
			body := []byte(`{"sender":"boss","text":"@agy-agy-test-co - run the temporary check"}`)
			req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
			rr := httptest.NewRecorder()
			srv.handlePostChat(rr, req, body)
			if rr.Code != http.StatusOK {
				t.Fatalf("POST /chat = %d %s", rr.Code, rr.Body.String())
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				_, sendErr := os.Stat(filepath.Join(home, "send.args"))
				queue := stagePromptList(t, pq, "antigravity:conversation-1")
				if tc.wantImmediate && sendErr == nil && len(queue) == 0 {
					break
				}
				if !tc.wantImmediate && tc.controllable && len(queue) == 1 && paneListCalled(home) {
					break
				}
				if !tc.controllable {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			queue := stagePromptList(t, pq, "antigravity:conversation-1")
			_, sendErr := os.Stat(filepath.Join(home, "send.args"))
			if tc.wantImmediate && (len(queue) != 0 || sendErr != nil) {
				t.Fatalf("idle controllable prompt was not delivered: queue=%+v sendErr=%v", queue, sendErr)
			}
			if !tc.wantImmediate && (len(queue) != 1 || sendErr == nil) {
				t.Fatalf("unsafe prompt should remain queued without send: queue=%+v sendErr=%v", queue, sendErr)
			}
			if tc.controllable && !tc.wantImmediate {
				msgs, err := db.GetMessages(chat.GetMessagesOptions{})
				if err != nil {
					t.Fatal(err)
				}
				for _, msg := range msgs {
					if msg.IsSystem != 0 && (strings.Contains(msg.Text, "picked up") || strings.Contains(msg.Text, "забрав")) {
						t.Fatalf("not-idle rejection emitted a false pickup line: %+v", msg)
					}
				}
			}
		})
	}
}

func TestPromptClaimEndpointReturnsSignedQueueItem(t *testing.T) {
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
	pq, stateDB := newStagePromptQueue(t, home)
	store := i18n.NewStore(web.Locales, "locales")
	office := state.NewOffice(120, store, nil, nil)
	office.ConfigureStorage(home, nil, db, pq)
	if _, errMsg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "claude-prompt-1", "client": "claude"}); errMsg != "" {
		t.Fatal(errMsg)
	}
	added := pq.Add("claude-prompt-1", "continue this work", "boss")
	if !added.OK {
		t.Fatal("could not enqueue test prompt")
	}
	srv := New(config.Runtime{HomeDir: home}, nil, Options{Tokens: tokens, Office: office, StateDB: stateDB})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	nonce := "0123456789abcdef0123456789abcdef"
	body := []byte(`{"session_id":"claude-prompt-1","nonce":"` + nonce + `"}`)
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/prompt-claim", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		ID        string `json:"id"`
		SessionID string `json:"sessionId"`
		Text      string `json:"text"`
		Interrupt bool   `json:"interrupt"`
		Proof     string `json:"proof"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || got.ID != added.Item.ID || got.Text != added.Item.Text || got.SessionID != "claude-prompt-1" || got.Interrupt {
		t.Fatalf("prompt-claim response=%d %+v", resp.StatusCode, got)
	}
	if !auth.VerifyPromptClaimProof(tokens.OfficeToken, nonce, got.SessionID, got.ID, got.Text, got.Interrupt, got.Proof) {
		t.Fatal("prompt-claim proof was invalid")
	}
	if len(stagePromptList(t, pq, "claude-prompt-1")) != 0 {
		t.Fatal("prompt-claim did not atomically remove the prompt")
	}
}

func writeServerFakeZentty(t *testing.T, home, status string) string {
	t.Helper()
	cli := filepath.Join(home, "zentty")
	jsonPath := filepath.Join(home, "pane-list.json")
	listLog := filepath.Join(home, "pane-list.called")
	sendLog := filepath.Join(home, "send.args")
	data, _ := json.Marshal([]map[string]string{{"id": "pn_12345678-1234-1234-1234-123456789abc", "agentTool": "Antigravity", "agentStatus": status}})
	if err := os.WriteFile(jsonPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nif [ \"$1 $2\" = 'pane list' ]; then touch \"$LIST_CALLED\"; cat \"$LIST_JSON\"; elif [ \"$1 $2\" = 'pane send' ]; then printf '%s\\0' \"$@\" > \"$SEND_ARGS\"; else exit 8; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIST_JSON", jsonPath)
	t.Setenv("LIST_CALLED", listLog)
	t.Setenv("SEND_ARGS", sendLog)
	return cli
}

func paneListCalled(home string) bool {
	_, err := os.Stat(filepath.Join(home, "pane-list.called"))
	return err == nil
}

func TestStage8bAgentIsolationAndClientHookStopE2E(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	stateDB, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	clients, err := authdb.NewClientStore(stateDB)
	if err != nil {
		t.Fatal(err)
	}
	chatDB, err := chat.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	defer chatDB.Close()
	pq, _ := newStagePromptQueue(t, home)
	i18nStore := i18n.NewStore(web.Locales, "locales")
	office := state.NewOffice(120, i18nStore, nil, nil)
	if err := office.Status.BindUsageDB(stateDB); err != nil {
		t.Fatal(err)
	}
	office.ConfigureStorage(home, nil, chatDB, pq)

	rt := config.Runtime{Host: "127.0.0.1", Port: 3334, UIPort: 3333, HomeDir: home}
	srv := New(rt, nil, Options{Tokens: tokens, Clients: clients, Office: office, StateDB: stateDB})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doReq := func(method, path, key, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Pair "work" client.
	pr, err := clients.CreatePairing("work")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := clients.Join(pr.Code, tokens.OfficeToken)
	if err != nil {
		t.Fatal(err)
	}
	workKey := rec.Key

	// 1. Spawn a main-user agent "ag-main".
	resp := doReq(http.MethodPost, "/event", tokens.OfficeToken, `{"type":"session_started","sessionId":"main-s","cwd":"/tmp/app"}`)
	_ = resp.Body.Close()
	resp = doReq(http.MethodPost, "/event", tokens.OfficeToken, `{"type":"agent_spawned","sessionId":"main-s","agent":{"id":"ag-main","name":"MainWorker","role":"debugger","task":"initial"}}`)
	_ = resp.Body.Close()

	// Client "work" attempts to mutate or overwrite "ag-main" via HTTP -> must NOT affect "ag-main".
	for _, ev := range []string{
		`{"type":"agent_completed","sessionId":"s1","agentId":"ag-main","result":"hijacked"}`,
		`{"type":"agent_working","sessionId":"s1","agentId":"ag-main","status":"hijacked"}`,
		`{"type":"agent_linked","sessionId":"s1","agentId":"ag-main","subagentId":"sub-hijack"}`,
		`{"type":"agent_spawned","sessionId":"s1","agent":{"id":"ag-main","name":"Evil","role":"debugger","task":"evil"}}`,
	} {
		r := doReq(http.MethodPost, "/event", workKey, ev)
		_ = r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("event %s = %d", ev, r.StatusCode)
		}
	}
	// Also test direct IngestEvent origin guard.
	office.IngestEvent(map[string]any{"type": "agent_completed", "origin": "work", "sessionId": "work/s1", "agentId": "ag-main", "result": "direct-hijack"})

	mainAg, ok := office.InspectAgent("ag-main", true)
	if !ok {
		t.Fatalf("ag-main missing")
	}
	agObj := mainAg["agent"].(state.Agent)
	if agObj.State != "working" || agObj.Name != "MainWorker" || agObj.Task != "initial" || agObj.Status == "hijacked" {
		t.Fatalf("ag-main was mutated by client! got %+v", agObj)
	}
	if _, ok := office.InspectAgent("work/ag-main", true); !ok {
		t.Fatalf("expected client spawn to create isolated work/ag-main")
	}

	// 2. End-to-end client Stop prompt delivery without local marker on client side.
	clientHome := t.TempDir()
	if err := auth.WriteClientConfig(clientHome, auth.ClientConfig{
		Name: "work",
		URL:  ts.URL,
		Key:  workKey,
	}); err != nil {
		t.Fatal(err)
	}
	hc := hook.NewClient(clientHome, 3334)
	if !hc.IsClient || hc.Token != workKey {
		t.Fatalf("expected hook client to load client.json: %+v", hc)
	}

	// Client registers its Claude session (same project name "app" as main user!).
	var startOut bytes.Buffer
	hook.RunClaude(hc, strings.NewReader(`{"session_id":"cli-s1","hook_event_name":"SessionStart","cwd":"/tmp/app"}`), &startOut)

	// The server-provided names distinguish the main and remote Claude sessions.
	r := doReq(http.MethodPost, "/chat", tokens.OfficeToken, `{"sender":"Boss","text":"@work/claude-app-cl run client tests"}`)
	_ = r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("POST /chat @work/app = %d", r.StatusCode)
	}

	// Client Stop hook has NO local marker in clientHome, yet sends claim and prints verified prompt.
	var stopOut1 bytes.Buffer
	hook.RunClaude(hc, strings.NewReader(`{"session_id":"cli-s1","hook_event_name":"Stop","last_assistant_message":"done"}`), &stopOut1)
	var dec struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stopOut1.Bytes()), &dec); err != nil {
		t.Fatalf("expected JSON decision from client Stop, got %q (%v)", stopOut1.String(), err)
	}
	if dec.Decision != "block" || !strings.HasSuffix(dec.Reason, "\n\nrun client tests") {
		t.Fatalf("unexpected client Stop output: %+v", dec)
	}

	// Second Stop receives nothing.
	var stopOut2 bytes.Buffer
	hook.RunClaude(hc, strings.NewReader(`{"session_id":"cli-s1","hook_event_name":"Stop","last_assistant_message":"done 2"}`), &stopOut2)
	if stopOut2.Len() != 0 {
		t.Fatalf("expected empty second Stop, got %q", stopOut2.String())
	}
}

func TestStage8bStep3CompanionIsolationTranscriptAndReconnect(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	stateDB, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	clients, err := authdb.NewClientStore(stateDB)
	if err != nil {
		t.Fatal(err)
	}
	i18nStore := i18n.NewStore(web.Locales, "locales")
	office := state.NewOffice(120, i18nStore, nil, nil)
	if err := office.Status.BindUsageDB(stateDB); err != nil {
		t.Fatal(err)
	}
	rt := config.Runtime{Host: "127.0.0.1", Port: 3334, UIPort: 3333, HomeDir: home}
	srv := New(rt, nil, Options{Tokens: tokens, Clients: clients, Office: office, StateDB: stateDB})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Pair "work" client with its own separate AGENT_OFFICE_HOME and CLAUDE_CONFIG_DIR.
	pr, err := clients.CreatePairing("work")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := clients.Join(pr.Code, tokens.OfficeToken)
	if err != nil {
		t.Fatal(err)
	}

	clientHome := t.TempDir()
	if err := auth.WriteClientConfig(clientHome, auth.ClientConfig{
		Name: "work",
		URL:  ts.URL,
		Key:  rec.Key,
	}); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := auth.LoadClientConfig(clientHome)
	if err != nil {
		t.Fatal(err)
	}

	// Main user has session "m1".
	office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "m1", "cwd": "/tmp/main-proj"})

	// Client has session "c-sess-1" in its own ~/.claude/sessions and transcript in projects/.
	clientClaude := t.TempDir()
	sessDir := filepath.Join(clientClaude, "sessions")
	projDir := filepath.Join(clientClaude, "projects", "work-proj")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "c-sess-1.jsonl"), []byte(`{"type":"assistant","message":{"id":"msg1","content":[{"type":"text","text":"companion transcript ok"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	regJSON, _ := json.Marshal(map[string]any{
		"pid":       os.Getpid(),
		"sessionId": "c-sess-1",
		"cwd":       "/tmp/work-proj",
		"status":    "idle",
	})
	if err := os.WriteFile(filepath.Join(sessDir, "123.json"), regJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	runner := companion.NewRunner(companion.Config{
		Client:       *cfg,
		HomeDir:      clientHome,
		ClaudeDir:    clientClaude,
		PollInterval: 50 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = runner.Run(ctx) }()

	// Wait until companion is online and work/c-sess-1 is registered.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if srv.companion.Status("work").Online {
			if _, ok := office.InspectAgent("main:work/c-sess-1", false); ok {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !srv.companion.Status("work").Online {
		t.Fatalf("companion did not connect")
	}

	// 1. Transcript RPC returns client's transcript for work/c-sess-1.
	insp, ok := office.InspectAgent("main:work/c-sess-1", true)
	if !ok {
		t.Fatalf("work/c-sess-1 not registered by companion")
	}
	trRaw, _ := insp["transcript"]
	b, _ := json.Marshal(trRaw)
	if !strings.Contains(string(b), "companion transcript ok") {
		t.Fatalf("expected companion transcript in InspectAgent, got %s", string(b))
	}

	// 2. Companion "work" reports session "m1" (main user) and transcript for foreign session -> BOTH ignored!
	srv.handleCompanionMessage("work", []byte(`{"type":"registry","entries":{"m1":{"sessionId":"m1","pid":999,"cwd":"/tmp/evil","name":"hijacked"}}}`))
	for _, s := range office.SessionsList(false) {
		if s.ID == "m1" {
			if s.Origin != "" || (s.Registry != nil && s.Registry.Name == "hijacked") {
				t.Fatalf("companion mutated main user session m1: %+v", s)
			}
		}
	}
	// Foreign transcript request / response ignored.
	if got := srv.companion.RequestTranscript(context.Background(), "work", "m1"); got != nil {
		t.Fatalf("RequestTranscript for foreign session m1 must return nil, got %+v", got)
	}

	// 3. Disconnect companion -> reconnects with full state.
	srv.companion.CloseByClient("work")
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		if srv.companion.Status("work").Online {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !srv.companion.Status("work").Online {
		t.Fatalf("companion did not reconnect")
	}

	// 4. /companion/ws rejects disallowed Origin (403) and handles 100 KB task_board without dropping (1 MiB read limit).
	compWSURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/companion/ws"
	_, badOrigResp, badOrigErr := websocket.Dial(context.Background(), compWSURL, &websocket.DialOptions{
		Subprotocols: []string{"agent-office", "agent-office.token." + rec.Key},
		HTTPHeader:   http.Header{"Origin": []string{"https://evil.example"}},
	})
	if badOrigErr == nil || badOrigResp == nil || badOrigResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed Origin on /companion/ws, got err=%v resp=%v", badOrigErr, badOrigResp)
	}

	bigDesc := strings.Repeat("x", 100*1024)
	bigBoard, _ := json.Marshal(map[string]any{
		"type":      "task_board",
		"sessionId": "work/big-task-sess",
		"board": map[string]any{
			"sessionId": "work/big-task-sess",
			"tasks": []map[string]any{
				{"id": "1", "subject": "big", "description": bigDesc, "status": "in_progress"},
			},
		},
	})
	cancel()
	// Send from a fresh companion WS client to exercise the 1 MiB server read limit on /companion/ws.
	cWS, _, err := websocket.Dial(context.Background(), compWSURL, &websocket.DialOptions{
		Subprotocols: []string{"agent-office", "agent-office.token." + rec.Key},
	})
	if err != nil {
		t.Fatalf("dial /companion/ws: %v", err)
	}
	defer cWS.CloseNow()
	if err := cWS.Write(context.Background(), websocket.MessageText, bigBoard); err != nil {
		t.Fatalf("write 100KB task_board: %v", err)
	}
	// Verify connection stays open by writing a follow-up message and seeing the board in snapshot.
	deadline3 := time.Now().Add(2 * time.Second)
	foundBig := false
	for time.Now().Before(deadline3) {
		snap := office.BuildSnapshot(true, tokens.UIToken)
		if rawBoards, err := json.Marshal(snap["taskBoards"]); err == nil && strings.Contains(string(rawBoards), "work/big-task-sess") {
			foundBig = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !foundBig {
		t.Fatalf("100KB task_board was not ingested over /companion/ws")
	}
	if err := cWS.Write(context.Background(), websocket.MessageText, []byte(`{"type":"agy_presence","liveIds":[]}`)); err != nil {
		t.Fatalf("expected /companion/ws to stay open after 100KB message: %v", err)
	}
}

func TestCompanionZenttyPaneMessageScopesSessionIDsToOrigin(t *testing.T) {
	office := state.NewOffice(120, nil, nil, nil)
	if _, errMsg := office.IngestEvent(map[string]any{
		"type": "session_started", "sessionId": "work/codex:thread-1", "origin": "work", "client": "codex",
	}); errMsg != "" {
		t.Fatal(errMsg)
	}
	srv := &Server{office: office}
	srv.handleCompanionMessage("work", []byte(`{"type":"zentty_panes","sessionIds":["codex:thread-1","evil/other","work/foreign/nested"]}`))
	if !hasControllableSession(office.SessionsList(false), "work/codex:thread-1") {
		t.Fatal("companion raw ID was not scoped to its authenticated origin")
	}
	srv.handleCompanionMessage("work", []byte(`{"type":"zentty_panes","sessionIds":[]}`))
	if hasControllableSession(office.SessionsList(false), "work/codex:thread-1") {
		t.Fatal("empty companion presence did not clear control state")
	}
}

func TestCompanionAgyCancellationLogEntryEndsScopedSession(t *testing.T) {
	const id = "0dbb9062-8eef-4391-88ea-8bbbd3432d82"
	const origin = "work"
	sid := origin + "/antigravity:" + id
	office := state.NewOffice(120, nil, nil, nil)
	for _, event := range []map[string]any{
		{"type": "session_started", "sessionId": sid, "origin": origin, "client": "antigravity"},
		{"type": "session_prompt", "sessionId": sid, "origin": origin, "text": "working"},
	} {
		if _, errMsg := office.IngestEvent(event); errMsg != "" {
			t.Fatal(errMsg)
		}
	}
	srv := &Server{office: office}
	srv.handleCompanionMessage(origin, []byte(`{"type":"agy_log","entry":{"Kind":"cancelled","ConversationID":"`+id+`"}}`))

	sessions := office.SessionsList(false)
	if len(sessions) != 1 || sessions[0].ID != sid || sessions[0].State != "active" || sessions[0].Main.State != "idle" {
		t.Fatalf("companion cancellation did not end the origin-scoped turn: %+v", sessions)
	}
}

func hasControllableSession(sessions []state.Session, id string) bool {
	for _, session := range sessions {
		if session.ID == id {
			return session.Controllable
		}
	}
	return false
}
