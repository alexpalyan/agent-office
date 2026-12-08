package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/web"
)

func TestStage5HookToolRoutes(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	i18nStore := i18n.NewStore(web.Locales, "locales")
	office := state.NewOffice(120, i18nStore, nil, nil)
	rt := config.Runtime{Host: "127.0.0.1", Port: 3334, UIPort: 3333, HomeDir: home}
	srv := New(rt, nil, Options{Tokens: tokens, Office: office})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	postHook := func(path, tok, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Unauthenticated -> 401
	resp := postHook("/hook/codex", "", `{"session_id":"c1"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("unauthed /hook/codex = %d, want 401", resp.StatusCode)
	}

	// Unknown tool -> 404
	resp = postHook("/hook/unknown", tokens.OfficeToken, `{}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("unknown tool = %d, want 404", resp.StatusCode)
	}

	// Malformed JSON or empty payload -> 204 (never 500, never auto-approves)
	for _, tool := range []string{"codex", "antigravity", "gemini"} {
		resp = postHook("/hook/"+tool, tokens.OfficeToken, `{bad json`)
		_ = resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatalf("malformed /hook/%s = %d, want 204", tool, resp.StatusCode)
		}
	}

	// Antigravity PreToolUse with valid nonce opens pending permission (never auto-allows)
	// and returns wait: { pollMs, deadline }.
	nonce := "0123456789abcdef0123456789abcdef"
	resp = postHook("/hook/antigravity?event=PreToolUse&nonce="+nonce, tokens.OfficeToken, `{
		"conversationId": "agy-conv-1",
		"workspacePaths": ["/tmp/proj"],
		"toolCall": {"name": "run_command", "args": {"CommandLine": "rm -rf /tmp/x"}}
	}`)
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	_ = resp.Body.Close()
	waitObj, okWait := out["wait"].(map[string]any)
	if resp.StatusCode != 200 || out["permissionId"] == nil || !okWait || waitObj["pollMs"] == nil || waitObj["deadline"] == nil {
		t.Fatalf("expected permissionId and wait{pollMs,deadline} from antigravity PreToolUse, got status=%d body=%+v", resp.StatusCode, out)
	}

	// 200 KB PostToolUse payload on /hook/codex must return 200 (1 MB TOOL_JSON_LIMIT).
	bigOutput := strings.Repeat("a", 200*1024)
	resp = postHook("/hook/codex", tokens.OfficeToken, `{"session_id":"c-big","hook_event_name":"PostToolUse","tool_name":"Bash","tool_output":"`+bigOutput+`"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("200 KB PostToolUse on /hook/codex = %d, want 200", resp.StatusCode)
	}

	// Before human clicks Allow/Deny, permission stays pending with no decision.
	permID := out["permissionId"].(string)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/permission/"+permID+"?wait=0", nil)
	req.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
	pollResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var pollBody map[string]any
	_ = json.NewDecoder(pollResp.Body).Decode(&pollBody)
	_ = pollResp.Body.Close()
	if pollBody["status"] != "pending" || pollBody["decision"] != nil {
		t.Fatalf("expected pending with no decision before human action, got %+v", pollBody)
	}
}

func TestCodexPermissionWaitAndTerminalHandoffProof(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
	office.ConfigureStorage(home, nil, nil, nil)
	if _, code, msg := office.UpdateSettings(map[string]any{"answerPermissions": true}); code != 200 || msg != "" {
		t.Fatalf("enable answerPermissions: status=%d message=%q", code, msg)
	}
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334, UIPort: 3333, HomeDir: home}, nil, Options{Tokens: tokens, Office: office})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	nonce := "0123456789abcdef0123456789abcdef"
	payload := `{"session_id":"cx-terminal","hook_event_name":"PermissionRequest","cwd":"/tmp/codex-project","tool_name":"Bash","tool_input":{"command":"touch marker.txt","secret":"omit"}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/hook/codex?event=PermissionRequest&nonce="+nonce, strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var opened map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&opened)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || opened["permissionId"] == nil {
		t.Fatalf("Codex permission open = %d %+v", resp.StatusCode, opened)
	}
	id := opened["permissionId"].(string)
	rec, ok := office.Perms.Get(id)
	if !ok || rec.SessionID != "codex:cx-terminal" || rec.ToolName != "Bash" || rec.Detail != "touch marker.txt" || rec.Deadline-rec.CreatedAt < 9*60*1000 {
		t.Fatalf("unexpected Codex permission record: %+v", rec)
	}
	decisionReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/permission/"+id, strings.NewReader(`{"decision":"terminal"}`))
	decisionReq.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	decisionResp, err := http.DefaultClient.Do(decisionReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = decisionResp.Body.Close()
	if decisionResp.StatusCode != http.StatusOK {
		t.Fatalf("terminal handoff decision = %d, want 200", decisionResp.StatusCode)
	}
	pollReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/permission/"+id+"?wait=0", nil)
	pollReq.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
	pollResp, err := http.DefaultClient.Do(pollReq)
	if err != nil {
		t.Fatal(err)
	}
	var polled map[string]any
	_ = json.NewDecoder(pollResp.Body).Decode(&polled)
	_ = pollResp.Body.Close()
	proof, _ := polled["proof"].(string)
	if polled["status"] != "resolved_elsewhere" || polled["decision"] != "terminal" || !hook.VerifyPermissionProof(tokens.OfficeToken, nonce, id, "terminal", proof) {
		t.Fatalf("terminal decision proof invalid: %+v", polled)
	}
}

func TestCodexStopClaimOnceAndAuth(t *testing.T) {
	home := t.TempDir()
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte("#!/bin/sh\nexit 9\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin)
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	pq := chat.NewPromptQueue(filepath.Join(home, chat.MarkerDirName))
	i18nStore := i18n.NewStore(web.Locales, "locales")
	office := state.NewOffice(120, i18nStore, nil, nil)
	office.PromptQueue = pq
	rt := config.Runtime{Host: "127.0.0.1", Port: 3334, UIPort: 3333, HomeDir: home}
	srv := New(rt, nil, Options{Tokens: tokens, Office: office})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	postHook := func(path, token, body string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Register hooked codex session.
	resp := postHook("/hook/codex?event=SessionStart", tokens.OfficeToken, `{"session_id":"c-stop-1","cwd":"/tmp/proj-codex"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("SessionStart = %d, want 200", resp.StatusCode)
	}

	// 2. Queuing a prompt without UI/Office token is rejected (401).
	resp = postHook("/chat", "", `{"sender":"Boss","text":"@proj-codex run build"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("unauthed /chat @mention = %d, want 401", resp.StatusCode)
	}

	// 3. Queuing with Office token succeeds and creates safe marker codex.c-stop-1.
	resp = postHook("/chat", tokens.OfficeToken, `{"sender":"Boss","text":"@proj-codex run build"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("authed /chat @mention = %d, want 200", resp.StatusCode)
	}
	deadline := time.Now().Add(2 * time.Second)
	readyForStop := false
	for time.Now().Before(deadline) {
		delivered := false
		for _, session := range office.SessionsList(false) {
			if session.ID == "codex:c-stop-1" && session.Main.LastPromptAt > 0 {
				delivered = true
			}
		}
		if delivered && len(pq.List("codex:c-stop-1")) == 1 {
			readyForStop = true
			break // Immediate delivery failed and restored the prompt before exercising Stop.
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !readyForStop {
		t.Fatal("immediate Codex failure did not restore prompt for Stop")
	}
	markerPath, ok := chat.MarkerPath(filepath.Join(home, chat.MarkerDirName), "codex:c-stop-1")
	if !ok {
		t.Fatalf("MarkerPath failed")
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("expected marker %s: %v", markerPath, err)
	}

	// 4. First Stop claim delivers prompt with valid office-prompt proof.
	nonce1 := "0123456789abcdef0123456789abcdef"
	resp = postHook("/hook/codex?event=Stop&nonce="+nonce1+"&claim=1", tokens.OfficeToken, `{"session_id":"c-stop-1","last_assistant_message":"done"}`)
	var out1 struct {
		Prompt *struct {
			ID    string `json:"id"`
			Text  string `json:"text"`
			Proof string `json:"proof"`
		} `json:"prompt"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out1)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || out1.Prompt == nil || out1.Prompt.Text != "run build" {
		t.Fatalf("expected delivered prompt on first Stop claim, got status=%d body=%+v", resp.StatusCode, out1)
	}
	mac := hmac.New(sha256.New, []byte(tokens.OfficeToken))
	mac.Write([]byte("office-prompt\n" + nonce1 + "\n" + out1.Prompt.ID + "\nrun build"))
	if out1.Prompt.Proof != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("invalid prompt proof: got %s", out1.Prompt.Proof)
	}

	// 5. Second Stop claim returns empty (no infinite loop).
	nonce2 := "fedcba9876543210fedcba9876543210"
	resp = postHook("/hook/codex?event=Stop&nonce="+nonce2+"&claim=1", tokens.OfficeToken, `{"session_id":"c-stop-1","last_assistant_message":"done again"}`)
	var out2 struct {
		Prompt any `json:"prompt"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out2)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || out2.Prompt != nil {
		t.Fatalf("expected no prompt on second Stop claim, got status=%d body=%+v", resp.StatusCode, out2)
	}

	// 6. claim=1 on /hook/gemini and /hook/antigravity must NEVER deliver queued prompts.
	for _, tc := range []struct {
		tool string
		sid  string
		path string
		body string
	}{
		{
			tool: "antigravity",
			sid:  "antigravity:agy-claim-1",
			path: "/hook/antigravity?event=Stop&nonce=" + nonce1 + "&claim=1",
			body: `{"conversationId":"agy-claim-1"}`,
		},
		{
			tool: "gemini",
			sid:  "gemini:gem-claim-1",
			path: "/hook/gemini?event=AfterAgent&nonce=" + nonce1 + "&claim=1",
			body: `{"session_id":"gem-claim-1"}`,
		},
	} {
		if res := pq.Add(tc.sid, "should stay queued", "Boss"); !res.OK {
			t.Fatalf("pq.Add(%q) failed: %+v", tc.sid, res)
		}
		resp = postHook(tc.path, tokens.OfficeToken, tc.body)
		var outOther struct {
			Prompt any `json:"prompt"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&outOther)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || outOther.Prompt != nil {
			t.Fatalf("%s claim=1 must not deliver prompt, got status=%d body=%+v", tc.tool, resp.StatusCode, outOther)
		}
		if len(pq.List(tc.sid)) != 1 {
			t.Fatalf("%s prompt should remain queued", tc.tool)
		}
	}
}
