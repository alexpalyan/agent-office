package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/web"
)

func TestUnknownMentionFromTrustedPageReturnsSystemLineAnd404(t *testing.T) {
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
	translations := i18n.NewStore(web.Locales, "locales")
	translations.SetLanguage("uk")
	office := state.NewOffice(120, translations, nil, nil)
	office.ConfigureStorage(home, nil, db, nil)
	srv := New(config.Runtime{Host: "127.0.0.1", HomeDir: home}, nil, Options{Tokens: tokens, Office: office})
	for _, name := range []string{"golf", "alpha", "foxtrot", "bravo", "echo", "charlie", "delta"} {
		if _, errMsg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "session-" + name, "title": name, "cwd": "/tmp/" + name}); errMsg != "" {
			t.Fatal(errMsg)
		}
	}
	if _, errMsg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "codex-zeta", "client": "codex", "title": "zeta", "cwd": "/tmp/zeta"}); errMsg != "" {
		t.Fatal(errMsg)
	}
	if _, errMsg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "ended-old", "title": "old"}); errMsg != "" {
		t.Fatal(errMsg)
	}
	_, _ = office.IngestEvent(map[string]any{"type": "session_ended", "sessionId": "ended-old"})

	body, _ := json.Marshal(map[string]string{"sender": "Owner", "text": "@nobody run the tests"})
	req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader(string(body)))
	req.Host = "127.0.0.1"
	req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	response := httptest.NewRecorder()
	srv.handlePostChat(response, req, body)
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", response.Code, response.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	want := "Нема сесії @nobody. Доступні: @claude-alpha-se, @claude-bravo-se, @claude-charlie-se, @claude-delta-se, @claude-echo-se, @claude-foxtrot-se, …"
	if payload["error"] != want {
		t.Fatalf("error = %q, want %q", payload["error"], want)
	}
	messages, err := db.GetMessages(chat.GetMessagesOptions{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Sender != "system" || messages[0].IsSystem != 1 || messages[0].Text != want {
		t.Fatalf("messages = %+v, want only the unknown-mention system line", messages)
	}
}

func TestUnknownMentionFromUntrustedPageRemainsNormalChatMessage(t *testing.T) {
	home := t.TempDir()
	db, err := chat.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
	office.ConfigureStorage(home, nil, db, nil)
	srv := New(config.Runtime{Host: "127.0.0.1", HomeDir: home}, nil, Options{Office: office})
	body := []byte(`{"sender":"Guest","text":"@nobody keep this as a normal message"}`)
	req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader(string(body)))
	req.Host = "127.0.0.1"
	response := httptest.NewRecorder()
	srv.handlePostChat(response, req, body)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", response.Code, response.Body.String())
	}
	messages, err := db.GetMessages(chat.GetMessagesOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Sender != "Guest" || messages[0].Text != "@nobody keep this as a normal message" || messages[0].IsSystem != 0 {
		t.Fatalf("messages = %+v, want normal user message", messages)
	}
}

func TestUnknownMentionInMiddleOfMessageIsNotSpecial(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.NewTokens()
	if err != nil {
		t.Fatal(err)
	}
	db, err := chat.OpenDB(filepath.Join(home, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
	office.ConfigureStorage(home, nil, db, nil)
	srv := New(config.Runtime{Host: "127.0.0.1", HomeDir: home}, nil, Options{Tokens: tokens, Office: office})
	body := []byte(`{"sender":"Owner","text":"Email owner@nobody.example for details"}`)
	req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader(string(body)))
	req.Host = "127.0.0.1"
	req.Header.Set("Authorization", "Bearer "+tokens.UIToken)
	response := httptest.NewRecorder()
	srv.handlePostChat(response, req, body)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", response.Code, response.Body.String())
	}
	messages, err := db.GetMessages(chat.GetMessagesOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].IsSystem != 0 {
		t.Fatalf("messages = %+v, want normal chat message", messages)
	}
}

func TestUnknownMentionLineUsesOriginQualifiedNamesAndEmptyState(t *testing.T) {
	office := state.NewOffice(120, i18n.NewStore(web.Locales, "locales"), nil, nil)
	srv := New(config.Runtime{}, nil, Options{Office: office})
	line := srv.unknownMentionLine("missing", []chat.MentionTarget{{
		ID: "work/codex:thread", State: "active", Client: "codex", Origin: "work", Project: "remote-project",
	}})
	if !strings.Contains(line, "@work/codex-remote-project-th") {
		t.Fatalf("origin-qualified mention missing from line: %q", line)
	}
	empty := srv.unknownMentionLine("missing", nil)
	if !strings.Contains(empty, "no active sessions") {
		t.Fatalf("empty active-session state missing: %q", empty)
	}
}
