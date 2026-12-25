package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReadTailSecurityAndFolding(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}

	jsonlPath := filepath.Join(projDir, "sess.jsonl")
	content := "" +
		`{"type":"user","message":{"content":[{"type":"text","text":"hi"}]}}` + "\n" +
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"Checking"}]}}` + "\n" +
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","name":"Bash"}]}}` + "\n"
	if err := os.WriteFile(jsonlPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	entries := ReadTail(jsonlPath, []string{root}, 8)
	if len(entries) != 1 || entries[0].Text != "Checking" || entries[0].Kind != "said" {
		t.Fatalf("unexpected transcript entries: %+v", entries)
	}

	// File outside allowedRoots must be refused.
	outside := filepath.Join(t.TempDir(), "secret.jsonl")
	if err := os.WriteFile(outside, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadTail(outside, []string{root}, 8); got != nil {
		t.Fatalf("expected outside file to be refused, got %+v", got)
	}
}

func TestReadCodexAsyncQuestionsFromRolloutAfterLatestUserMessage(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout-test.jsonl")
	rollout := strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"q-old","type":"agentMessage","delivery":"async","questions":[{"title":"Old question?","options":["old"]}]}}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"next prompt"}]}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"q-new","type":"agentMessage","delivery":"async","questions":[{"title":"Which route?","options":["Local","Remote"]}]}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ReadCodexAsyncQuestions(path, []string{root}, 0)
	want := []AsyncQuestion{{Question: "Which route?", Options: []string{"Local", "Remote"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadCodexAsyncQuestions() = %#v, want %#v", got, want)
	}
	if got := ReadCodexAsyncQuestions(filepath.Join(root, "missing.jsonl"), []string{root}, 0); got != nil {
		t.Fatalf("missing rollout returned questions: %#v", got)
	}
}

func TestReadCodexAsyncQuestionsClampsQuestionPayload(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout-test.jsonl")
	rollout := `{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"q","type":"agentMessage","delivery":"async","questions":[{"title":"` + strings.Repeat("q", 450) + `","options":["` + strings.Repeat("o", 200) + `"]}]}}}` + "\n"
	if err := os.WriteFile(path, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ReadCodexAsyncQuestions(path, []string{root}, 0)
	if len(got) != 1 || len([]rune(got[0].Question))+len([]rune(got[0].Options[0])) != 500 {
		t.Fatalf("question payload was not clamped to 500 runes: %#v", got)
	}
}

func TestReadCodexAsyncQuestionsSkipsOlderRolloutItems(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout-test.jsonl")
	rollout := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-08T12:00:00Z","payload":{"type":"item_completed","item":{"id":"old","type":"agentMessage","delivery":"async","questions":[{"title":"Old?"}]}}}`,
		`{"type":"event_msg","timestamp":"2026-12-08T12:00:02Z","payload":{"type":"item_completed","item":{"id":"new","type":"agentMessage","delivery":"async","questions":[{"title":"New?"}]}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 12, 8, 12, 0, 1, 0, time.UTC).UnixMilli()
	got := ReadCodexAsyncQuestions(path, []string{root}, since)
	if len(got) != 1 || got[0].Question != "New?" {
		t.Fatalf("questions after %d = %#v, want only New?", since, got)
	}
}

func TestReadOpenCodexQuestionsRequiresAcceptedUnansweredActiveTurn(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout-questions.jsonl")
	rows := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-25T12:00:00Z","payload":{"type":"task_started"}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call_ok","arguments":"{\"questions\":[{\"title\":\"Pick a fruit\",\"options\":[\"Apple\",\"Banana\"]},{\"title\":\"Pick a size\",\"options\":[\"Small\",\"Large\"]}]}"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_ok","output":"{\"accepted\":true}"}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call_rejected","arguments":"{\"questions\":[{\"title\":\"Ignore me\",\"options\":[\"No\"]}]}"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_rejected","output":"failed to parse function arguments"}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call_bad","arguments":"{\"question\":\"not supported\"}"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_bad","output":"{\"accepted\":true}"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	wantID := `["request_user_input_async","call_ok",0]`
	got := ReadOpenCodexQuestions(path, []string{root})
	want := []CodexQuestion{
		{QuestionID: wantID, Title: "Pick a fruit", Options: []string{"Apple", "Banana"}},
		{QuestionID: `["request_user_input_async","call_ok",1]`, Title: "Pick a size", Options: []string{"Small", "Large"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("open questions = %#v, want %#v", got, want)
	}

	reply := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<send_user_message_question_reply>[{\"answer\":\"Banana\",\"question\":\"Pick a fruit\",\"questionItemId\":\"[\\\"request_user_input_async\\\",\\\"call_ok\\\",0]\"}]</send_user_message_question_reply>"}]}}`
	ended := `{"type":"event_msg","payload":{"type":"task_complete"}}`
	if err := os.WriteFile(path, []byte(rows+reply+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := ReadOpenCodexQuestions(path, []string{root}); len(got) != 1 || got[0].QuestionID != `["request_user_input_async","call_ok",1]` {
		t.Fatalf("partially answered questions = %#v", got)
	}
	eventReply := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"Text","text":"<send_user_message_question_reply>[{\"answer\":\"Apple\",\"question\":\"Pick a fruit\",\"questionItemId\":\"[\\\"request_user_input_async\\\",\\\"call_ok\\\",0]\"}]</send_user_message_question_reply>"}]}}}`
	if err := os.WriteFile(path, []byte(rows+eventReply+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !CodexQuestionAnswered(path, []string{root}, wantID) {
		t.Fatal("event_msg UserMessage reply was not confirmed")
	}
	if err := os.WriteFile(path, []byte(rows+ended+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := ReadOpenCodexQuestions(path, []string{root}); len(got) != 0 {
		t.Fatalf("completed turn returned open questions: %#v", got)
	}
}

func TestCodexTurnStateTracksLatestLifecycleEvent(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout-state.jsonl")
	rows := `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" + `{"type":"event_msg","payload":{"type":"task_completed"}}` + "\n"
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	state, known := CodexTurnState(path, []string{root})
	if !known || state != "idle" {
		t.Fatalf("state=(%q,%t), want idle", state, known)
	}
	if err := os.WriteFile(path, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	state, known = CodexTurnState(path, []string{root})
	if !known || state != "running" {
		t.Fatalf("state=(%q,%t), want running", state, known)
	}
}

func TestCodexTurnStateInfersRunningFromOversizedRolloutTail(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout-long.jsonl")
	row := `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"still working"}]}}` + "\n"
	started := `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n"
	data := started + strings.Repeat(row, (CodexTailBytes/len(row))+200)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	state, known := CodexTurnState(path, []string{root})
	if !known || state != "running" {
		t.Fatalf("oversized active rollout=(%q,%t), want running", state, known)
	}
	completed := `{"type":"event_msg","payload":{"type":"task_complete"}}` + "\n"
	if err := os.WriteFile(path, []byte(data+completed), 0o600); err != nil {
		t.Fatal(err)
	}
	state, known = CodexTurnState(path, []string{root})
	if !known || state != "idle" {
		t.Fatalf("oversized completed rollout=(%q,%t), want idle", state, known)
	}
	small := filepath.Join(root, "rollout-small.jsonl")
	if err := os.WriteFile(small, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	state, known = CodexTurnState(small, []string{root})
	if known || state != "" {
		t.Fatalf("small unmarked rollout=(%q,%t), want unknown", state, known)
	}
}

func TestLastAssistantModelUsesAllowedClaudeTranscript(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	data := "" +
		`{"type":"assistant","message":{"model":"claude-sonnet-4-5","content":[]}}` + "\n" +
		`{"type":"user","message":{"model":"ignored"}}` + "\n" +
		`{"type":"assistant","message":{"model":"claude-opus-4-5","content":[]}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LastAssistantModel(path, []string{root}); got != "claude-opus-4-5" {
		t.Fatalf("LastAssistantModel() = %q, want last assistant model", got)
	}
	if got := LastAssistantModel(path, []string{t.TempDir()}); got != "" {
		t.Fatalf("LastAssistantModel() outside allowed root = %q, want empty", got)
	}
	synthetic := filepath.Join(root, "synthetic.jsonl")
	if err := os.WriteFile(synthetic, []byte(`{"type":"assistant","message":{"model":"<synthetic>"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LastAssistantModel(synthetic, []string{root}); got != "" {
		t.Fatalf("LastAssistantModel() = %q, want synthetic model ignored", got)
	}
}

func TestReadTailForSupportsClaudeCodexAndAgy(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name, client, content string
		want                  []Entry
	}{
		{
			name: "Claude folds blocks and summarizes tool input", client: "claude",
			content: "" +
				`{"type":"assistant","timestamp":"2026-06-01T12:00:00Z","message":{"id":"m1","content":[{"type":"text","text":"Checking files"}]}}` + "\n" +
				`{"type":"assistant","timestamp":"2026-06-01T12:00:00Z","message":{"id":"m1","content":[{"type":"tool_use","name":"Bash","input":{"command":"ls /tmp"}}]}}` + "\n",
			want: []Entry{{ID: "m1", At: int64Ptr(1780315200000), Kind: "said", Text: "Checking files"}},
		},
		{
			name: "Codex function call", client: "codex",
			content: `{"timestamp":"2026-06-01T12:00:01Z","type":"response_item","payload":{"type":"function_call","name":"Bash","arguments":"{\"command\":\"printf hello\"}"}}` + "\n",
			want:    []Entry{},
		},
		{
			name: "agy thought and tool call", client: "antigravity",
			content: `{"type":"PLANNER_RESPONSE","created_at":"2026-06-01T12:00:02Z","thinking":"Inspect the fixture","tool_calls":[{"name":"Read","args":{"file_path":"/tmp/fake.go"}}],"content":"Reading fixture"}` + "\n",
			want: []Entry{
				{At: int64Ptr(1780315202000), Kind: "thought", Text: "Inspect the fixture"},
				{At: int64Ptr(1780315202000), Kind: "said", Text: "Reading fixture"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(root, strings.ReplaceAll(tt.client, "/", "_")+".jsonl")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			got := ReadTailFor(path, []string{root}, tt.client, 8)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ReadTailFor() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestReadTailForFiltersToolsBeforeEntryLimit(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	var lines []string
	for i := 0; i < 10; i++ {
		lines = append(lines, `{"type":"assistant","message":{"id":"tool-`+strconv.Itoa(i)+`","content":[{"type":"tool_use","name":"Bash","input":{"command":"echo tool"}}]}}`)
	}
	lines = append(lines,
		`{"type":"assistant","message":{"id":"reply-1","content":[{"type":"text","text":"First reply"}]}}`,
		`{"type":"assistant","message":{"id":"reply-2","content":[{"type":"text","text":"Second reply"}]}}`,
	)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ReadTailFor(path, []string{root}, "claude", DefaultMaxEntries)
	if len(got) != 2 || got[0].Text != "First reply" || got[1].Text != "Second reply" {
		t.Fatalf("ReadTailFor() = %#v, want both replies after filtering tools", got)
	}
}

func int64Ptr(value int64) *int64 { return &value }

func TestReadClaudeLastReplyKeepsFullMainTurn(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	rows := []string{
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"go"}]}}`,
		`{"type":"assistant","message":{"id":"a","content":[{"type":"text","text":"First\n  paragraph"},{"type":"tool_use","name":"Read"}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ignored"}]}}`,
		`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"side"}]}}`,
		`{"type":"assistant","message":{"id":"b","content":[{"type":"text","text":"Second"}]}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadClaudeLastReply(path, []string{root}); got != "First\n  paragraph\n\nSecond" {
		t.Fatalf("reply = %q", got)
	}
	if got := ReadClaudeLastReply(filepath.Join(root, "missing.jsonl"), []string{root}); got != "" {
		t.Fatalf("missing reply = %q", got)
	}
}

func TestReadClaudeLastReplyClampsAt64KiB(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	large := strings.Repeat("x", ClaudeReplyMaxBytes+100)
	line := `{"type":"assistant","message":{"content":[{"type":"text","text":"` + large + `"}]}}`
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ReadClaudeLastReply(path, []string{root})
	if !strings.HasSuffix(got, "…") || len(got) > ClaudeReplyMaxBytes {
		t.Fatalf("reply size=%d suffix=%q", len(got), got[len(got)-3:])
	}
}

func TestClaudeLastTurnEndedUsesLatestMainChainRow(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"assistant","message":{"stop_reason":"end_turn"}}`+"\n"+`{"type":"assistant","isSidechain":true,"message":{"stop_reason":"tool_use"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !ClaudeLastTurnEnded(path, []string{root}) {
		t.Fatal("sidechain changed main-chain end_turn")
	}
	if err := os.WriteFile(path, []byte(`{"type":"assistant","message":{"stop_reason":"end_turn"}}`+"\n"+`{"type":"assistant","message":{"stop_reason":"tool_use"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ClaudeLastTurnEnded(path, []string{root}) {
		t.Fatal("unfinished latest turn reported ended")
	}
}

func TestClaudeLastTurnEndedRecognizesInterruptRowsAfterTimestamp(t *testing.T) {
	for _, name := range []string{"claude-interrupted-tool-use.jsonl", "claude-interrupted-turn.jsonl"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			data, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "session.jsonl")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			after := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
			if !ClaudeLastTurnEndedAfter(path, []string{root}, after) {
				t.Fatal("new Claude interruption was not treated as end of turn")
			}
			if ClaudeLastTurnEndedAfter(path, []string{root}, after.Add(3*time.Millisecond)) {
				t.Fatal("interruption older than threshold was accepted")
			}
		})
	}
}

func TestClaudeLastTurnEndedRecognizesOfficeInterruptButNotNextPrompt(t *testing.T) {
	root := t.TempDir()
	data, err := os.ReadFile(filepath.Join("testdata", "claude-office-interrupt.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if !ClaudeLastTurnEnded(path, []string{root}) {
		t.Fatal("office interrupt was not treated as end of turn")
	}
	stopRow := `{"type":"system","timestamp":"2026-12-25T12:00:03Z","subtype":"informational","content":"Prompt dropped by a hook: Stopped from the office","promptSubmitEnding":{"ending":{"kind":"dropped_by_hook","reason":"Stopped from the office"},"promptKept":false}}` + "\n"
	withoutStop := strings.Replace(string(data), stopRow, "", 1)
	if err := os.WriteFile(path, []byte(withoutStop), 0o600); err != nil {
		t.Fatal(err)
	}
	if ClaudeLastTurnEnded(path, []string{root}) {
		t.Fatal("tool result alone was treated as end of turn")
	}
	newPrompt := `{"type":"user","timestamp":"2026-12-25T12:00:04Z","message":{"content":"continue"}}` + "\n"
	if err := os.WriteFile(path, append(data, []byte(newPrompt)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if ClaudeLastTurnEnded(path, []string{root}) {
		t.Fatal("new user prompt did not reopen the Claude turn")
	}
}

func TestClaudeLastTurnEndedDoesNotTreatQuotedInterruptMarkerAsCompletion(t *testing.T) {
	for name, content := range map[string]json.RawMessage{
		"string":     json.RawMessage(`"The task mentions [Request interrupted by user] as an example."`),
		"text block": json.RawMessage(`[{"type":"text","text":"The task mentions [Request interrupted by user for tool use] as an example."}]`),
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "session.jsonl")
			row, err := json.Marshal(map[string]any{"type": "user", "timestamp": "2026-12-24T14:00:00.002Z", "message": map[string]any{"content": content}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(row, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			after := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
			if ClaudeLastTurnEndedAfter(path, []string{root}, after) {
				t.Fatal("quoted interrupt marker was treated as completion")
			}
		})
	}
}
