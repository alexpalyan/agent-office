package hook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func setupTestClient(t *testing.T, handler http.Handler) (*Client, string, *httptest.Server) {
	t.Helper()
	home := t.TempDir()
	tok := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := auth.WriteSecretFile(filepath.Join(home, auth.AuthTokenFile), tok); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/state/panes") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	c := NewClient(home, 3334)
	c.BaseURL = ts.URL
	return c, home, ts
}

func TestResumeMismatchFromPaneStateIsLogged(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"reason":"resume-failed"}`))
	}))
	defer ts.Close()
	t.Setenv("ZENTTY_PANE_ID", "pn_01234567-89ab-cdef-0123-456789abcdef")
	t.Setenv("ZENTTY_PANE_TOKEN", strings.Repeat("a", 64))
	t.Setenv("ZENTTY_WORKLANE_ID", "wl_01234567-89ab-cdef-0123-456789abcdef")
	t.Setenv("ZENTTY_INSTANCE_SOCKET", "/tmp/zentty.sock")
	c := &Client{BaseURL: ts.URL, Token: strings.Repeat("b", 64), HTTP: ts.Client(), Now: time.Now}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	updateZenttyPane(c, "claude:opened-a-new-session", "claude", false)
	if !strings.Contains(output.String(), "[hire-run] resume-failed") {
		t.Fatalf("resume mismatch was not logged: %q", output.String())
	}
}

func TestClaudeHookRecordsAndRemovesZenttyPane(t *testing.T) {
	home := t.TempDir()
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var requests []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ts := r.Header.Get("X-Office-Timestamp")
		if r.Header.Get("X-Office-Signature") != SignBytes(token, r.Method, r.URL.RequestURI(), ts, body) {
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()
	t.Setenv("AGENT_OFFICE_RUN", "")
	t.Setenv("ZENTTY_PANE_ID", "pn_12345678-1234-1234-1234-123456789abc")
	t.Setenv("ZENTTY_PANE_TOKEN", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("ZENTTY_INSTANCE_SOCKET", filepath.Join(home, "ipc", "zentty.sock"))
	t.Setenv("ZENTTY_CLI_BIN", filepath.Join(home, "zentty"))
	c := &Client{HomeDir: home, BaseURL: ts.URL, Token: token, HTTP: ts.Client()}
	input := `{"session_id":"claude-s1","hook_event_name":"SessionStart"}`
	RunClaude(c, strings.NewReader(input), &bytes.Buffer{})
	if len(requests) < 1 || requests[0] != "POST /state/panes" {
		t.Fatalf("start requests=%v", requests)
	}
	if _, err := os.Stat(filepath.Join(home, zentty.DirName)); !os.IsNotExist(err) {
		t.Fatalf("hook created legacy pane files: %v", err)
	}
	t.Setenv("ZENTTY_PANE_TOKEN", "")
	RunClaude(c, strings.NewReader(`{"session_id":"claude-s1","hook_event_name":"SessionEnd"}`), &bytes.Buffer{})
	if len(requests) < 3 || requests[2] != "DELETE /state/panes/claude-s1" {
		t.Fatalf("end requests=%v", requests)
	}
}

func TestPaneHookRetriesAfterServerUnavailable(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "pn_12345678-1234-1234-1234-123456789abc")
	t.Setenv("ZENTTY_PANE_TOKEN", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("ZENTTY_INSTANCE_SOCKET", "/tmp/zentty.sock")
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; w.WriteHeader(http.StatusNoContent) }))
	defer ts.Close()
	c := &Client{BaseURL: "http://127.0.0.1:1", Token: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Timeout: 10 * time.Millisecond}
	updateZenttyPane(c, "claude-retry", "claude", false)
	c.BaseURL = ts.URL
	updateZenttyPane(c, "claude-retry", "claude", false)
	if !called {
		t.Fatal("later hook event did not retry pane registration")
	}
}

func TestGeminiRelayStoresOnlyValidatedTranscriptForHiredPaneBeforeOfficeRunGate(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	officeHome := filepath.Join(t.TempDir(), "office")
	if err := os.MkdirAll(filepath.Join(officeHome, "hired"), 0o700); err != nil {
		t.Fatal(err)
	}
	pane := "pn_12345678-1234-1234-1234-123456789abc"
	recordPath := filepath.Join(officeHome, "hired", pane+".json")
	initial := `{"agent":"gemini","worklaneId":"wl_12345678-1234-1234-1234-123456789abc","pid":2,"agentPid":3,"bootTime":"2026-12-16T00:00:00Z","createdAt":"2026-12-16T00:00:00Z","transcriptPath":""}`
	if err := os.WriteFile(recordPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(userHome, ".gemini", "tmp", "synthetic-project", "chats", "session-synthetic.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcriptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcriptPath, []byte(`{"id":"synthetic","type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_HIRED", "1")
	t.Setenv("AGENT_OFFICE_RUN", "1")
	t.Setenv("ZENTTY_PANE_ID", pane)
	c := &Client{HomeDir: officeHome}
	c.UpdateHiredTranscript = func(paneID, path string) bool {
		if paneID != pane {
			return false
		}
		data, err := os.ReadFile(recordPath)
		if err != nil {
			return false
		}
		var rec map[string]any
		if json.Unmarshal(data, &rec) != nil {
			return false
		}
		rec["transcriptPath"] = path
		data, err = json.Marshal(rec)
		if err != nil {
			return false
		}
		return os.WriteFile(recordPath, data, 0o600) == nil
	}
	var output bytes.Buffer
	RunRelay(c, "gemini", "SessionStart", strings.NewReader(`{"transcript_path":`+quoteJSON(transcriptPath)+`}`), &output)
	var got struct {
		Agent          string `json:"agent"`
		TranscriptPath string `json:"transcriptPath"`
	}
	data, err := os.ReadFile(recordPath)
	if err != nil || json.Unmarshal(data, &got) != nil {
		t.Fatalf("updated hired record: %v", err)
	}
	if got.Agent != "gemini" || got.TranscriptPath != transcriptPath {
		t.Fatalf("updated record=%#v", got)
	}

	if err := os.WriteFile(recordPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_HIRED", "")
	RunRelay(c, "gemini", "SessionStart", strings.NewReader(`{"transcript_path":`+quoteJSON(transcriptPath)+`}`), &output)
	data, err = os.ReadFile(recordPath)
	if err != nil || json.Unmarshal(data, &got) != nil || got.TranscriptPath != "" {
		t.Fatalf("non-hired Gemini changed hired record: record=%#v err=%v", got, err)
	}
}

func TestGeminiRelayIgnoresForeignOrSymlinkTranscriptPath(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("symlink fixture is Unix-only")
	}
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	officeHome := filepath.Join(t.TempDir(), "office")
	if err := os.MkdirAll(filepath.Join(officeHome, "hired"), 0o700); err != nil {
		t.Fatal(err)
	}
	pane := "pn_12345678-1234-1234-1234-123456789abc"
	recordPath := filepath.Join(officeHome, "hired", pane+".json")
	initial := `{"agent":"gemini","worklaneId":"wl_12345678-1234-1234-1234-123456789abc","pid":2,"agentPid":3,"bootTime":"2026-12-16T00:00:00Z","createdAt":"2026-12-16T00:00:00Z","transcriptPath":""}`
	if err := os.WriteFile(recordPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "session-foreign.jsonl")
	if err := os.WriteFile(outside, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(userHome, ".gemini", "tmp", "synthetic-project", "chats", "session-link.jsonl")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Setenv("AGENT_OFFICE_HIRED", "1")
	t.Setenv("AGENT_OFFICE_RUN", "1")
	t.Setenv("ZENTTY_PANE_ID", pane)
	c := &Client{HomeDir: officeHome}
	for _, transcriptPath := range []string{outside, link} {
		payload, _ := json.Marshal(map[string]string{"transcript_path": transcriptPath})
		RunRelay(c, "gemini", "SessionStart", strings.NewReader(string(payload)), &bytes.Buffer{})
	}
	data, err := os.ReadFile(recordPath)
	if err != nil || strings.Contains(string(data), "session-") {
		t.Fatalf("invalid transcript path was stored: %s, %v", data, err)
	}
}

func quoteJSON(value string) string {
	b, _ := json.Marshal(value)
	return string(b)
}

func TestCodexRelayRecordsNamespacedSessionOnlyWithValidZenttyEnv(t *testing.T) {
	home := t.TempDir()
	var sessions []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/state/panes" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		sessions = append(sessions, p.SessionID)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()
	t.Setenv("AGENT_OFFICE_RUN", "")
	t.Setenv("ZENTTY_PANE_ID", "pn_12345678-1234-1234-1234-123456789abc")
	t.Setenv("ZENTTY_PANE_TOKEN", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("ZENTTY_INSTANCE_SOCKET", filepath.Join(home, "ipc", "zentty.sock"))
	t.Setenv("ZENTTY_CLI_BIN", "")
	c := &Client{HomeDir: home, BaseURL: ts.URL, Token: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", HTTP: ts.Client()}
	RunRelay(c, "codex", "PostToolUse", strings.NewReader(`{"session_id":"cx1"}`), &bytes.Buffer{})
	if len(sessions) != 1 || sessions[0] != "codex:cx1" {
		t.Fatalf("pane requests=%v", sessions)
	}
	t.Setenv("ZENTTY_INSTANCE_SOCKET", "relative/zentty.sock")
	badHome := t.TempDir()
	c.HomeDir = badHome
	RunRelay(c, "codex", "PostToolUse", strings.NewReader(`{"session_id":"cx2"}`), &bytes.Buffer{})
	if len(sessions) != 1 {
		t.Fatalf("invalid socket sent pane request: %v", sessions)
	}
}

func makePermProof(token, nonce, id, decision string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(nonce + id + decision))
	return hex.EncodeToString(m.Sum(nil))
}

func makePromptProof(token, nonce, id, text string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte("office-prompt\n" + nonce + "\n" + id + "\n" + text))
	return hex.EncodeToString(m.Sum(nil))
}

func TestClaudePermissionRequestProofMatrix(t *testing.T) {
	permStdin := `{"hook_event_name":"PermissionRequest","session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"},"permission_suggestions":[{"type":"addRules"}]}`

	// 1. Valid allow-remember + valid proof -> prints exact hookSpecificOutput echoing stdin suggestions.
	var capturedNonce string
	c, home, ts := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/event" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			capturedNonce, _ = body["nonce"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "permissionId": "abcdef01"})
			return
		}
		if r.URL.Path == "/permission/abcdef01" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":   "allowed",
				"decision": "allow-remember",
				"proof":    makePermProof("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", capturedNonce, "abcdef01", "allow-remember"),
			})
		}
	}))
	defer ts.Close()
	if err := auth.WriteSecretFile(filepath.Join(home, "answer-permissions"), "1"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	RunClaude(c, strings.NewReader(permStdin), &out)
	if !strings.Contains(out.String(), `"hookEventName":"PermissionRequest"`) || !strings.Contains(out.String(), `"updatedPermissions":[{"type":"addRules"}]`) {
		t.Fatalf("unexpected PermissionRequest output: %q", out.String())
	}

	// 2. Wrong proof, 401, 500, bad JSON, expired deadline -> prints NOTHING.
	badCases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"wrong_proof", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/event" {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "permissionId": "abcdef01"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "allowed", "decision": "allow", "proof": "0000"})
		}},
		{"http_401", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}},
		{"http_500", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}},
		{"bad_json", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/event" {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "permissionId": "abcdef01"})
				return
			}
			_, _ = w.Write([]byte("{not-json"))
		}},
		{"expired_deadline", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/event" {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "permissionId": "abcdef01"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "pending", "deadline": float64(time.Now().Add(-10 * time.Second).UnixMilli())})
		}},
		{"redirect_not_followed", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:1/evil", http.StatusFound)
		}},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			c2, h2, ts2 := setupTestClient(t, tc.handler)
			defer ts2.Close()
			_ = auth.WriteSecretFile(filepath.Join(h2, "answer-permissions"), "1")
			var buf bytes.Buffer
			RunClaude(c2, strings.NewReader(permStdin), &buf)
			if buf.Len() != 0 {
				t.Fatalf("%s: expected empty stdout, got %q", tc.name, buf.String())
			}
		})
	}
}

func TestClaudeStopPromptClaimProof(t *testing.T) {
	c, home, ts := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		nonce, _ := body["nonce"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"prompt": map[string]any{
				"id":    "p1",
				"text":  "fix tests",
				"proof": makePromptProof("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", nonce, "p1", "fix tests"),
			},
		})
	}))
	defer ts.Close()

	pqDir := filepath.Join(home, "prompt-queue")
	_ = os.MkdirAll(pqDir, 0o700)
	_ = os.WriteFile(filepath.Join(pqDir, "s1"), nil, 0o600)

	var out bytes.Buffer
	RunClaude(c, strings.NewReader(`{"hook_event_name":"Stop","session_id":"s1"}`), &out)
	if !strings.Contains(out.String(), `"decision":"block"`) || !strings.Contains(out.String(), "fix tests") {
		t.Fatalf("expected Stop block decision with prompt, got %q", out.String())
	}

	// Forged prompt proof must print nothing.
	cBad, hBad, tsBad := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"prompt": map[string]any{"id": "p1", "text": "evil", "proof": "deadbeef"},
		})
	}))
	defer tsBad.Close()
	_ = os.MkdirAll(filepath.Join(hBad, "prompt-queue"), 0o700)
	_ = os.WriteFile(filepath.Join(hBad, "prompt-queue", "s1"), nil, 0o600)

	var outBad bytes.Buffer
	RunClaude(cBad, strings.NewReader(`{"hook_event_name":"Stop","session_id":"s1"}`), &outBad)
	if outBad.Len() != 0 {
		t.Fatalf("expected empty stdout for forged prompt proof, got %q", outBad.String())
	}
}

func TestRelayAntigravityGeminiCodexAndSharedLists(t *testing.T) {
	// File-write tools do not wait on office; agy keeps its own editor confirmation.
	c, _, ts := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	var out bytes.Buffer
	RunRelay(c, "antigravity", "PreToolUse", strings.NewReader(`{"conversationId":"c1","toolCall":{"name":"write_file"}}`), &out)
	if out.String() != `{}` {
		t.Fatalf("expected neutral reply for write_file, got %q", out.String())
	}

	// Gemini always prints {}.
	out.Reset()
	RunRelay(c, "gemini", "BeforeTool", strings.NewReader(`{"session_id":"g1"}`), &out)
	if out.String() != "{}" {
		t.Fatalf("expected {} for gemini, got %q", out.String())
	}

	// Codex prints nothing.
	out.Reset()
	RunRelay(c, "codex", "PreToolUse", strings.NewReader(`{"session_id":"cx1"}`), &out)
	if out.Len() != 0 {
		t.Fatalf("expected empty stdout for codex, got %q", out.String())
	}

	// agySkipPermissions ancestor detection.
	psMock := func(pid int) string {
		if pid == 50 {
			return "10 zsh"
		}
		if pid == 10 {
			return "1 /usr/local/bin/agy --dangerously-skip-permissions"
		}
		return ""
	}
	if !agySkipsPermissions(50, psMock) {
		t.Fatalf("expected agySkipsPermissions=true")
	}
}

func TestAgyPreToolUseAlwaysUsesNeutralReplyWithoutPermissionRequest(t *testing.T) {
	t.Setenv("AGENT_OFFICE_RUN", "")
	var requests []string
	c, _, ts := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.String())
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()
	for _, name := range []string{"run_command", "update_steps", "schedule", "edit_file"} {
		var out bytes.Buffer
		payload := `{"conversationId":"c1","toolCall":{"name":"` + name + `","args":{}}}`
		RunRelay(c, "antigravity", "PreToolUse", strings.NewReader(payload), &out)
		if out.String() != agyNeutral {
			t.Fatalf("%s: expected neutral output, got %q", name, out.String())
		}
	}
	if len(requests) != 4 {
		t.Fatalf("expected normal event telemetry for all tools, got %v", requests)
	}
	for _, request := range requests {
		if strings.Contains(request, "nonce=") {
			t.Fatalf("agy PreToolUse must never open an office permission request: %s", request)
		}
	}
}

func TestAgyDangerouslySkipPermissionsStillAllows(t *testing.T) {
	t.Setenv("AGENT_OFFICE_RUN", "1")
	c, _, ts := setupTestClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("skip-permissions hook unexpectedly contacted the office")
	}))
	defer ts.Close()
	parent := os.Getppid()
	lookup := func(pid int) string {
		if pid == parent {
			return "1 /usr/local/bin/agy --dangerously-skip-permissions"
		}
		return ""
	}

	var out bytes.Buffer
	runRelayWithProcessLookup(c, "antigravity", "PreToolUse", strings.NewReader(
		`{"conversationId":"c1","toolCall":{"name":"run_command"}}`,
	), &out, lookup)
	if out.String() != agyAllow {
		t.Fatalf("expected allow with --dangerously-skip-permissions, got %q", out.String())
	}
}

func TestCodexPermissionRelayDecisionsAndTerminalHandoff(t *testing.T) {
	for _, tc := range []struct {
		decision string
		status   string
		want     string
	}{
		{"allow", "allowed", `"decision":{"behavior":"allow"}`},
		{"deny", "denied", `"decision":{"behavior":"deny","message":"Denied from Agent Office"}`},
		{"terminal", "resolved_elsewhere", ""},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			var nonce string
			c, home, ts := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/hook/codex" {
					if r.URL.Query().Get("event") != "PermissionRequest" {
						t.Errorf("event query = %q", r.URL.Query().Get("event"))
					}
					nonce = r.URL.Query().Get("nonce")
					if len(nonce) != 32 {
						t.Errorf("nonce = %q", nonce)
					}
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					if body["tool_input"] == nil {
						t.Error("expected original tool_input to reach the office")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"permissionId": "abcdef01"})
					return
				}
				if r.URL.Path == "/permission/abcdef01" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"status":   tc.status,
						"deadline": time.Now().Add(time.Minute).UnixMilli(),
						"decision": tc.decision,
						"proof":    makePermProof("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", nonce, "abcdef01", tc.decision),
					})
					return
				}
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			}))
			defer ts.Close()
			if err := auth.WriteSecretFile(filepath.Join(home, "answer-permissions"), "1"); err != nil {
				t.Fatal(err)
			}

			var out bytes.Buffer
			RunRelay(c, "codex", "", strings.NewReader(`{"hook_event_name":"PermissionRequest","session_id":"cx1","tool_name":"Bash","tool_input":{"command":"touch marker.txt"}}`), &out)
			if tc.want == "" {
				if out.Len() != 0 {
					t.Fatalf("terminal handoff must return empty stdout, got %q", out.String())
				}
				return
			}
			if !strings.Contains(out.String(), tc.want) || strings.Contains(out.String(), "updatedInput") || strings.Contains(out.String(), "updatedPermissions") || strings.Contains(out.String(), "interrupt") {
				t.Fatalf("unexpected Codex hook decision output: %q", out.String())
			}
			var decoded map[string]any
			if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
				t.Fatalf("invalid output JSON: %v", err)
			}
		})
	}
}

func TestCodexPermissionRelayWithoutMarkerOrOfficeDecisionPrintsNothing(t *testing.T) {
	var posted bool
	c, _, ts := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted = true
		if r.URL.Path != "/hook/codex" || r.URL.Query().Get("event") != "PermissionRequest" || r.URL.Query().Get("nonce") != "" {
			t.Errorf("unexpected non-answering request: %s", r.URL.String())
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()
	var out bytes.Buffer
	RunRelay(c, "codex", "PermissionRequest", strings.NewReader(`{"session_id":"cx1","tool_name":"Bash"}`), &out)
	if !posted || out.Len() != 0 {
		t.Fatalf("without answer-permissions, expected notify-only request and empty output; posted=%v stdout=%q", posted, out.String())
	}

	c2, home2, ts2 := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewEncoder(w).Encode(map[string]any{"permissionId": "abcdef01"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "pending", "deadline": time.Now().Add(time.Minute).UnixMilli()})
	}))
	defer ts2.Close()
	if err := auth.WriteSecretFile(filepath.Join(home2, "answer-permissions"), "1"); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	runCodexPermissionRequestWithWait(c2, []byte(`{"session_id":"cx1","tool_name":"Bash"}`), &out, time.Millisecond)
	if out.Len() != 0 {
		t.Fatalf("permission timeout must return empty stdout, got %q", out.String())
	}

	c3, home3, ts3 := setupTestClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	if err := auth.WriteSecretFile(filepath.Join(home3, "answer-permissions"), "1"); err != nil {
		t.Fatal(err)
	}
	ts3.Close()
	out.Reset()
	started := time.Now()
	RunRelay(c3, "codex", "PermissionRequest", strings.NewReader(`{"session_id":"cx1","tool_name":"Bash"}`), &out)
	if out.Len() != 0 || time.Since(started) > 2*time.Second {
		t.Fatalf("unavailable office should release immediately with empty stdout; elapsed=%s stdout=%q", time.Since(started), out.String())
	}
}

func TestClassifyBashSignalsAndStatusLine(t *testing.T) {
	sigs := ClassifyBashSignals("npm run build && go test ./...", "PostToolUse", "office", false, nil)
	if len(sigs) != 2 || sigs[0]["kind"] != "build_ok" || sigs[1]["kind"] != "test_ok" {
		t.Fatalf("unexpected signals: %+v", sigs)
	}

	// StatusLine format matches status-line.sh.
	c := &Client{HomeDir: t.TempDir()}
	var out bytes.Buffer
	if code := RunStatusLine(c, false, strings.NewReader(`{
		"session_id":"s1",
		"model":{"display_name":"Claude Sonnet"},
		"context_window":{"used_percentage":42.4},
		"cost":{"total_cost_usd":1.234}
	}`), &out); code != 0 {
		t.Fatalf("regular status-line returned exit code %d", code)
	}
	if strings.TrimSpace(out.String()) != "Claude Sonnet · ctx 42% · $1.23" {
		t.Fatalf("unexpected status-line output: %q", out.String())
	}
}

func TestSubagentStatusLineSendsEmptyAndReturnsPostStatus(t *testing.T) {
	var requests int
	c, home, ts := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/status" {
			t.Errorf("unexpected request path %s", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode status body: %v", err)
			return
		}
		agents, ok := body["agents"].([]any)
		if !ok || len(agents) != 0 || body["sessionId"] != "session-empty" {
			t.Errorf("unexpected empty agent status body: %#v", body)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()

	prevPath := filepath.Join(home, "subagent-statusline-prev")
	if err := os.WriteFile(prevPath, []byte("printf should-not-run\\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	input := `{"session_id":"session-empty","tasks":[]}`
	if code := RunStatusLine(c, true, strings.NewReader(input), &output); code != 0 {
		t.Fatalf("empty subagent snapshot failed with code %d", code)
	}
	if requests != 1 || output.Len() != 0 {
		t.Fatalf("expected one POST and no stdout; requests=%d stdout=%q", requests, output.String())
	}

	requests = 0
	output.Reset()
	if code := RunStatusLine(c, true, strings.NewReader(`{"session_id":"session-empty"}`), &output); code == 0 {
		t.Fatal("missing tasks should fail")
	}
	if requests != 0 || output.Len() != 0 {
		t.Fatalf("malformed input should not POST or print; requests=%d stdout=%q", requests, output.String())
	}
}

func TestSubagentStatusLineFailsOnUnavailableOrUnsuccessfulPost(t *testing.T) {
	input := `{"session_id":"session-1","tasks":[]}`
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		noToken bool
	}{
		{"no_token", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), true},
		{"http_500", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, ts := setupTestClient(t, tc.handler)
			defer ts.Close()
			if tc.noToken {
				c.Token = ""
			}
			var output bytes.Buffer
			if code := RunStatusLine(c, true, strings.NewReader(input), &output); code == 0 {
				t.Fatal("expected nonzero exit code")
			}
			if output.Len() != 0 {
				t.Fatalf("unexpected stdout: %q", output.String())
			}
		})
	}
}

func TestSubagentStatusLineUsesClientKeyAfterJoin(t *testing.T) {
	home := t.TempDir()
	clientKey := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := auth.WriteClientConfig(home, auth.ClientConfig{
		Name: "joined-workstation",
		URL:  "http://127.0.0.1:3334",
		Key:  clientKey,
	}); err != nil {
		t.Fatal(err)
	}
	var requests int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ts := r.Header.Get("X-Office-Timestamp")
		got := r.Header.Get("X-Office-Signature")
		want := SignBytes(clientKey, http.MethodPost, "/status", ts, body)
		if got == "" || !hmac.Equal([]byte(got), []byte(want)) {
			t.Errorf("request was not signed with client.json key: got %q want %q", got, want)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()
	c := NewClient(home, 3334)
	c.BaseURL = ts.URL
	if !c.IsClient || c.Token != clientKey {
		t.Fatalf("client config was not loaded: %+v", c)
	}
	var output bytes.Buffer
	input := `{"session_id":"client-session","tasks":[]}`
	if code := RunStatusLine(c, true, strings.NewReader(input), &output); code != 0 {
		t.Fatalf("client subagent status failed with exit code %d", code)
	}
	if requests != 1 || output.Len() != 0 {
		t.Fatalf("expected one signed POST and no output; requests=%d stdout=%q", requests, output.String())
	}
}

func TestInsecureTokenRejectedByHookClient(t *testing.T) {
	home := t.TempDir()
	tokPath := filepath.Join(home, auth.AuthTokenFile)
	if err := os.WriteFile(tokPath, []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := NewClient(home, 3334)
	if c.Token != "" {
		t.Fatalf("expected 0644 token file to be rejected")
	}
}

func TestNewClientUsesClientJSONAndRejectsInsecure(t *testing.T) {
	home := t.TempDir()
	// Even if auth-token exists, valid client.json takes precedence.
	officeTok := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	clientKey := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := auth.WriteSecretFile(filepath.Join(home, auth.AuthTokenFile), officeTok); err != nil {
		t.Fatal(err)
	}
	if err := auth.WriteClientConfig(home, auth.ClientConfig{
		Name: "work",
		URL:  "http://127.0.0.1:4444",
		Key:  clientKey,
	}); err != nil {
		t.Fatal(err)
	}

	c := NewClient(home, 3334)
	if c.Token != clientKey || c.BaseURL != "http://127.0.0.1:4444" {
		t.Fatalf("expected client.json config, got BaseURL=%q Token=%q", c.BaseURL, c.Token)
	}

	// If client.json is insecure (0644), NewClient must NOT fall back to auth-token.
	if err := os.Chmod(filepath.Join(home, auth.ClientConfigFile), 0o644); err != nil {
		t.Fatal(err)
	}
	cBad := NewClient(home, 3334)
	if cBad.Token != "" {
		t.Fatalf("expected empty token for insecure client.json, got %q", cBad.Token)
	}
}

func TestClaudeHookReadsPIDFromRegistryNotParent(t *testing.T) {
	claudeDir := t.TempDir()
	sessDir := filepath.Join(claudeDir, "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Plant a registry entry for session "s-reg-1" with a distinct PID (not os.Getppid()).
	regPID := os.Getpid()
	if regPID == os.Getppid() {
		regPID = 424242
	}
	_ = os.WriteFile(filepath.Join(sessDir, "111.json"), []byte(`{"pid":`+strings.TrimSpace(
		func() string { return jsonNumber(regPID) }(),
	)+`,"sessionId":"s-reg-1"}`), 0o600)

	var gotEvents []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/state/panes") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var ev map[string]any
		_ = json.NewDecoder(r.Body).Decode(&ev)
		gotEvents = append(gotEvents, ev)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	c := &Client{
		HomeDir:   t.TempDir(),
		ClaudeDir: claudeDir,
		BaseURL:   srv.URL,
		Token:     "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		HTTP:      srv.Client(),
		Now:       time.Now,
	}
	var out bytes.Buffer
	RunClaude(c, strings.NewReader(`{"session_id":"s-reg-1","hook_event_name":"SessionStart"}`), &out)
	RunClaude(c, strings.NewReader(`{"session_id":"s-no-reg","hook_event_name":"SessionStart"}`), &out)

	if len(gotEvents) != 2 {
		t.Fatalf("expected 2 events, got %d", len(gotEvents))
	}
	if int(gotEvents[0]["pid"].(float64)) != regPID {
		t.Fatalf("expected registry pid %d, got %v", regPID, gotEvents[0]["pid"])
	}
	if _, hasPID := gotEvents[1]["pid"]; hasPID {
		t.Fatalf("expected no pid when session is absent from registry, got %v", gotEvents[1]["pid"])
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestCallKeyPythonParity(t *testing.T) {
	cases := []struct {
		tool string
		json string
		want string
	}{
		{
			tool: "Bash",
			json: `{"command":"npm test && echo <ok>","n":1.5}`,
			want: "1eb2b225345e94d9",
		},
		{
			tool: "Bash",
			json: `{"n":1.0,"z":{"b":"привіт","a":[1,2]}}`,
			want: "312131179f9e5227",
		},
		{
			tool: "Bash",
			json: `{"s":"emoji 🙂 ctrl \u0001 del \u007f","t":true,"nul":null}`,
			want: "e600d153890753ff",
		},
		{
			tool: "Bash",
			json: `{"ls":"line\u2028sep"}`,
			want: "71274695eee8bdb5",
		},
		{
			tool: "Bash",
			json: `{"cmd":"a\tb\nc \"q\" \\ x","big":12345678901234567890,"neg":-0.0}`,
			want: "dfd38c3d3b861d59",
		},
	}
	for _, tc := range cases {
		m, ok := readStdinJSON(strings.NewReader(tc.json))
		if !ok {
			t.Fatalf("readStdinJSON failed for %s", tc.json)
		}
		got := CallKey(tc.tool, m)
		if got != tc.want {
			t.Fatalf("CallKey(%s, %s) = %s, want %s", tc.tool, tc.json, got, tc.want)
		}
	}
}

func TestCodexStopPromptDeliverySecurityAndFormat(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sid := "019d8f4a-codex-1"
	payload := `{"session_id":"` + sid + `","hook_event_name":"Stop","last_assistant_message":"done"}`

	makeClientWithMarker := func(t *testing.T, url string) *Client {
		t.Helper()
		home := t.TempDir()
		marker, ok := chat.MarkerPath(filepath.Join(home, chat.MarkerDirName), "codex:"+sid)
		if !ok {
			t.Fatalf("MarkerPath failed")
		}
		if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return &Client{
			HomeDir: home,
			BaseURL: url,
			Token:   token,
			HTTP:    &http.Client{Timeout: 500 * time.Millisecond},
		}
	}

	// 1. Valid proof -> exact Codex Stop JSON {"decision":"block","reason":"..."}.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/state/panes") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path != "/hook/codex" || r.URL.Query().Get("event") != "Stop" || r.URL.Query().Get("claim") != "1" {
			t.Fatalf("unexpected request: %s", r.URL.String())
		}
		nonce := r.URL.Query().Get("nonce")
		mac := hmac.New(sha256.New, []byte(token))
		mac.Write([]byte("office-prompt\n" + nonce + "\nprompt-1\nrun tests"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":    true,
			"count": 1,
			"prompt": map[string]any{
				"id":    "prompt-1",
				"text":  "run tests",
				"proof": hex.EncodeToString(mac.Sum(nil)),
			},
		})
	}))
	defer srv.Close()

	var out bytes.Buffer
	RunRelay(makeClientWithMarker(t, srv.URL), "codex", "Stop", strings.NewReader(payload), &out)
	var dec struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &dec); err != nil {
		t.Fatalf("expected valid JSON output, got %q (%v)", out.String(), err)
	}
	if dec.Decision != "block" || !strings.HasSuffix(dec.Reason, "\n\nrun tests") {
		t.Fatalf("unexpected Codex Stop output: %+v", dec)
	}

	// 2. Bad proof, wrong-nonce proof, HTTP 500, and timeout -> empty stdout.
	badCases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{
			name: "wrong-proof",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"prompt": map[string]any{
						"id":    "prompt-1",
						"text":  "run tests",
						"proof": strings.Repeat("0", 64),
					},
				})
			},
		},
		{
			name: "other-nonce-proof",
			handler: func(w http.ResponseWriter, r *http.Request) {
				mac := hmac.New(sha256.New, []byte(token))
				mac.Write([]byte("office-prompt\n" + strings.Repeat("f", 32) + "\nprompt-1\nrun tests"))
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"prompt": map[string]any{
						"id":    "prompt-1",
						"text":  "run tests",
						"proof": hex.EncodeToString(mac.Sum(nil)),
					},
				})
			},
		},
		{
			name: "http-500",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
		},
		{
			name: "timeout",
			handler: func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(150 * time.Millisecond)
			},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			badSrv := httptest.NewServer(tc.handler)
			defer badSrv.Close()
			c := makeClientWithMarker(t, badSrv.URL)
			if tc.name == "timeout" {
				c.Timeout = 40 * time.Millisecond
				c.HTTP.Timeout = 40 * time.Millisecond
			}
			var buf bytes.Buffer
			RunRelay(c, "codex", "Stop", strings.NewReader(payload), &buf)
			if buf.Len() != 0 {
				t.Fatalf("%s: expected empty stdout, got %q", tc.name, buf.String())
			}
		})
	}
}

func TestClaudeAgentCompletionReportsWorkerStats(t *testing.T) {
	events := make(chan map[string]any, 1)
	client, _, srv := setupTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event map[string]any
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			t.Error(err)
		}
		events <- event
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	RunClaude(client, strings.NewReader(`{"session_id":"fixture","hook_event_name":"PostToolUse","tool_name":"Agent","tool_use_id":"test","tool_response":{"status":"completed","totalTokens":0,"totalDurationMs":1700,"totalToolUseCount":2,"resolvedModel":"claude-fixture"}}`), io.Discard)
	select {
	case event := <-events:
		for key, want := range map[string]any{
			"type": "agent_completed", "agentId": "agent-test", "tokens": 0.0,
			"durationMs": 1700.0, "toolUses": 2.0, "model": "claude-fixture",
		} {
			if event[key] != want {
				t.Errorf("event[%q] = %v, want %v", key, event[key], want)
			}
		}
	default:
		t.Fatal("hook did not send completion event")
	}
}
