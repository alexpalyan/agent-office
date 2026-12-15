package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/state"
)

func TestAgyStopRepliesImmediatelyAndAppliesDelayedTranscriptText(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "agy-delay", ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"USER_INPUT","content":"probe"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	office := state.NewOffice(120, nil, nil, nil)
	if _, msg := office.IngestEvent(map[string]any{
		"type": "session_started", "sessionId": "antigravity:agy-delay", "client": "antigravity", "transcriptPath": path,
	}); msg != "" {
		t.Fatal(msg)
	}
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334}, nil, Options{Tokens: tokens, Office: office})
	payload, err := json.Marshal(map[string]string{"conversationId": "agy-delay"}) // Stop can omit transcriptPath; the session has it already.
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3334/hook/antigravity?event=Stop", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+tokens.OfficeToken)
	started := time.Now()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Stop response status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if elapsed := time.Since(started); elapsed > 300*time.Millisecond {
		t.Fatalf("Stop hook took %s; delayed transcript polling must be asynchronous", elapsed)
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"PLANNER_RESPONSE","content":"delayed reply"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		sessions := office.SessionsList(true)
		if len(sessions) == 1 && sessions[0].Main.LastReply == "delayed reply" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("delayed transcript reply was not applied: %+v", office.SessionsList(true))
}
