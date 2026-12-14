package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexAdapterAndSafety(t *testing.T) {
	evs := TranslateCodex(map[string]any{
		"session_id":      "cx-1",
		"hook_event_name": "PreToolUse",
		"cwd":             "/tmp/demo-app",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": "go test ./..."},
		"model":           "o3",
	}, "", false)
	if len(evs) != 2 || evs[0]["type"] != "agent_working" || evs[1]["type"] != "session_model" {
		t.Fatalf("unexpected codex PreToolUse events: %+v", evs)
	}
	if evs[0]["sessionId"] != "codex:cx-1" || evs[0]["project"] != "demo-app" {
		t.Fatalf("unexpected sessionBase fields: %+v", evs[0])
	}

	// Codex PermissionRequest must never set answerable=true.
	permEvs := TranslateCodex(map[string]any{
		"session_id": "cx-1",
		"tool_name":  "Bash",
	}, "PermissionRequest", false)
	if len(permEvs) != 1 || permEvs[0]["answerable"] == true {
		t.Fatalf("codex PermissionRequest must not be answerable: %+v", permEvs)
	}
	answerable := TranslateCodex(map[string]any{
		"session_id": "cx-1",
		"tool_name":  "Bash",
		"tool_input": map[string]any{"command": "touch marker.txt", "secret": "do-not-show"},
	}, "PermissionRequest", true)
	if len(answerable) != 1 || answerable[0]["answerable"] != true || answerable[0]["detail"] != "touch marker.txt" {
		t.Fatalf("expected answerable Codex permission with short command detail, got %+v", answerable)
	}

	// Empty/unknown payloads produce nil.
	if TranslateCodex(nil, "PreToolUse", false) != nil || TranslateCodex(map[string]any{"session_id": "cx-1"}, "UnknownEvent", false) != nil {
		t.Fatalf("expected nil for invalid/unknown codex payload")
	}
}

func TestAntigravityAdapterAndSafety(t *testing.T) {
	p := map[string]any{
		"conversationId": "agy-1",
		"workspacePaths": []any{"/tmp/my-repo"},
		"toolCall": map[string]any{
			"name": "run_command",
			"args": map[string]any{"CommandLine": "ls -la"},
		},
	}

	// Without askOffice, PreToolUse must NOT emit answerable permission.
	evs := TranslateAntigravity(p, "PreToolUse", false)
	if len(evs) != 1 || evs[0]["type"] != "agent_working" {
		t.Fatalf("expected only agent_working without askOffice, got %+v", evs)
	}

	// Even when the server is configured to answer permissions, agy tool
	// confirmations are detected from its terminal screen instead.
	evs2 := TranslateAntigravity(p, "PreToolUse", true)
	if len(evs2) != 1 || evs2[0]["type"] != "agent_working" {
		t.Fatalf("agy PreToolUse must not create an office permission request, got %+v", evs2)
	}

	// Empty/unknown payloads produce nil.
	if TranslateAntigravity(nil, "PreToolUse", true) != nil || TranslateAntigravity(p, "", true) != nil {
		t.Fatalf("expected nil for invalid/empty antigravity payload")
	}

	// ask_question with questions[] populates questions and questionText.
	qEvs := TranslateAntigravity(map[string]any{
		"conversationId": "agy-1",
		"toolCall": map[string]any{
			"name": "ask_question",
			"args": map[string]any{
				"questions": []any{
					map[string]any{
						"question":        "Which DB?\nDetails",
						"options":         []any{"Postgres", "SQLite"},
						"is_multi_select": true,
					},
				},
			},
		},
	}, "PreToolUse", true)
	if len(qEvs) != 2 || qEvs[1]["kind"] != "agent-input" || qEvs[1]["summary"] != "Which DB?" {
		t.Fatalf("unexpected ask_question events: %+v", qEvs)
	}
	if qs, ok := qEvs[1]["questions"].([]map[string]any); !ok || len(qs) != 1 || qs[0]["multiSelect"] != true {
		t.Fatalf("expected structured questions[], got %+v", qEvs[1]["questions"])
	}
}

func TestAntigravityStopIncludesLatestCurrentTurnReply(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conversation", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := `{"type":"USER_INPUT","content":"old prompt"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","content":"old reply"}` + "\n" +
		`{"type":"USER_INPUT","content":"current prompt"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","content":"current reply"}` + "\n"
	if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	events := TranslateAntigravity(map[string]any{
		"conversationId": "agy-stop-test",
		"transcriptPath": path,
	}, "Stop", false)
	if len(events) != 1 || events[0]["type"] != "session_turn_end" || events[0]["text"] != "current reply" {
		t.Fatalf("Stop event = %+v, want current-turn reply", events)
	}
}

func TestAntigravityStopOmitsReplyForStaleMissingOrOutsideTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	stalePath := filepath.Join(root, "conversation", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(stalePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stalePath, []byte(`{"type":"USER_INPUT"}`+"\n"+`{"type":"PLANNER_RESPONSE","content":"previous reply"}`+"\n"+`{"type":"USER_INPUT"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"previous turn": stalePath,
		"missing":       filepath.Join(root, "missing", "transcript.jsonl"),
		"outside root":  filepath.Join(t.TempDir(), "transcript.jsonl"),
	} {
		t.Run(name, func(t *testing.T) {
			events := TranslateAntigravity(map[string]any{"conversationId": "agy-stop-test", "transcriptPath": path}, "Stop", false)
			if len(events) != 1 || events[0]["type"] != "session_turn_end" {
				t.Fatalf("Stop events = %+v", events)
			}
			if _, ok := events[0]["text"]; ok {
				t.Fatalf("Stop event unexpectedly included stale/untrusted reply: %+v", events[0])
			}
		})
	}
}

func TestLimitAgyReplyUsesMaxTextLenRunes(t *testing.T) {
	got := limitAgyReply(strings.Repeat("🙂", agyReplyMaxTextLen+1), agyReplyMaxTextLen)
	if runes := []rune(got); len(runes) != agyReplyMaxTextLen {
		t.Fatalf("reply rune count = %d, want %d", len(runes), agyReplyMaxTextLen)
	}
}

func TestAntigravityToolsNeverCreateAnswerablePermission(t *testing.T) {
	for _, name := range []string{"run_command", "schedule", "manage_task", "update_steps", "write_file"} {
		t.Run(name, func(t *testing.T) {
			evs := TranslateAntigravity(map[string]any{
				"conversationId": "agy-internal",
				"toolCall":       map[string]any{"name": name, "args": map[string]any{}},
			}, "PreToolUse", true)
			for _, ev := range evs {
				if ev["type"] == "session_needs_you" {
					t.Fatalf("tool opened an office permission request: %+v", ev)
				}
			}
			if len(evs) != 1 || evs[0]["type"] != "agent_working" {
				t.Fatalf("expected only working event, got %+v", evs)
			}
		})
	}
}

func TestGeminiAdapterAndSafety(t *testing.T) {
	evs := TranslateGemini(map[string]any{
		"session_id":        "gem-1",
		"hook_event_name":   "Notification",
		"notification_type": "ToolPermission",
		"message":           "Allow read?",
		"details":           map[string]any{"tool_name": "read_file"},
	}, "")
	if len(evs) != 1 || evs[0]["type"] != "session_needs_you" || evs[0]["answerable"] == true {
		t.Fatalf("unexpected gemini Notification events: %+v", evs)
	}

	// Non-ToolPermission Notification or unknown event -> nil.
	if TranslateGemini(map[string]any{"session_id": "gem-1", "notification_type": "Other"}, "Notification") != nil {
		t.Fatalf("expected nil for non-ToolPermission notification")
	}
	if TranslateGemini(nil, "BeforeTool") != nil {
		t.Fatalf("expected nil for nil gemini payload")
	}

	// BeforeModel carries llm_request.model -> session_model event.
	bm := TranslateGemini(map[string]any{
		"session_id": "gem-1",
		"llm_request": map[string]any{
			"model": "gemini-4-carbon-high",
		},
	}, "BeforeModel")
	if len(bm) != 1 || bm[0]["type"] != "session_model" || bm[0]["model"] != "gemini-4-carbon-high" || bm[0]["sessionId"] != "gemini:gem-1" {
		t.Fatalf("unexpected gemini BeforeModel events: %+v", bm)
	}
	if TranslateGemini(map[string]any{"session_id": "gem-1", "llm_request": map[string]any{}}, "BeforeModel") != nil {
		t.Fatalf("expected nil for BeforeModel without model")
	}
}

func TestSafelyCallRecover(t *testing.T) {
	got := safelyCall(func() []map[string]any {
		panic("boom")
	})
	if got != nil {
		t.Fatalf("expected nil on panic, got %+v", got)
	}
	if evs, ok := Translate("unknown", nil, "", false); ok || evs != nil {
		t.Fatalf("expected (nil, false) for unknown tool")
	}
}
