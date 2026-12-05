package state

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactForReadOnlyAllEventTypes(t *testing.T) {
	const secret = "SECRET_PROMPT_TEXT"

	var emitted []any
	office := NewOffice(120, nil, nil, func(ev any) {
		emitted = append(emitted, ev)
	})

	// Seed a session with sensitive prompt, reply, and error detail.
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_started",
		"sessionId": "s-redact",
		"cwd":       "/tmp/proj",
		"source":    "startup",
	})
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_prompt",
		"sessionId": "s-redact",
		"text":      secret,
	})
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_turn_end",
		"sessionId": "s-redact",
		"text":      secret,
	})
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_error",
		"sessionId": "s-redact",
		"error":     "rate_limit",
		"detail":    secret,
	})

	// Drive every known event type through IngestEvent so any new event type is covered automatically.
	for evType := range KnownEventTypes {
		emitted = nil
		body := map[string]any{
			"type":       evType,
			"sessionId":  "s-redact",
			"text":       secret,
			"detail":     secret,
			"subagentId": "sub-redact",
			"agentType":  "code-reviewer",
			"agentId":    "sub-redact",
			"taskId":     "t-1",
			"server":     "srv",
			"tool":       "tool",
			"kind":       "permission",
			"toolName":   "Bash",
			"phase":      "pre",
			"cwd":        "/tmp/proj",
			"model":      "claude-sonnet",
			"agent":      map[string]any{"id": "a-redact", "name": "Dev", "role": "coder"},
			"signals": []any{
				map[string]any{"kind": "test_failed", "command": secret, "error": secret, "detail": secret},
			},
		}
		_, _ = office.IngestEvent(body)

		for _, ev := range emitted {
			redacted := RedactForReadOnly(ev)
			if redacted == nil {
				continue
			}
			raw, err := json.Marshal(redacted)
			if err != nil {
				t.Fatalf("marshal redacted %s: %v", evType, err)
			}
			if strings.Contains(string(raw), secret) {
				t.Fatalf("event %q leaked secret after RedactForReadOnly: %s", evType, raw)
			}
		}
	}

	// Verify chat_message transcript types are dropped completely (nil).
	for _, msgType := range []string{"prompt", "reply", "thought"} {
		if got := RedactForReadOnly(map[string]any{"type": "chat_message", "msg_type": msgType, "text": secret}); got != nil {
			t.Fatalf("expected nil for chat_message msg_type=%s, got %+v", msgType, got)
		}
	}
	// Normal chat_message passes through.
	if got := RedactForReadOnly(map[string]any{"type": "chat_message", "text": "hi"}); got == nil {
		t.Fatalf("expected normal chat_message to pass through")
	}
}
