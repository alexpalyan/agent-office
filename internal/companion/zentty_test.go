package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/stateclient"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/transcript"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestZenttyPanesLoopSendsOnlySessionIDsInitially(t *testing.T) {
	home := t.TempDir()
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cli := filepath.Join(home, "zentty")
	if err := os.WriteFile(cli, []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '[{\"id\":%q}]'\n", "pn_12345678-1234-1234-1234-123456789abc")), 0o700); err != nil {
		t.Fatal(err)
	}
	record := zentty.PaneRecord{
		SessionID: "codex:thread-1",
		Tool:      "codex",
		PaneID:    "pn_12345678-1234-1234-1234-123456789abc",
		Token:     "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Socket:    filepath.Join(home, "ipc", "zentty.sock"),
		CLI:       cli,
	}
	if err := os.MkdirAll(filepath.Dir(record.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"panes": []statedb.Pane{{SessionID: record.SessionID, Tool: record.Tool, PaneID: record.PaneID, Token: record.Token, Socket: record.Socket, CLI: record.CLI}}})
	}))
	defer server.Close()
	if err := auth.WriteClientConfig(home, auth.ClientConfig{Name: "work", URL: server.URL, Key: key}); err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(Config{HomeDir: home})
	runner.sendCh = make(chan []byte, 2)
	ctx, cancel := context.WithCancel(context.Background())
	client, err := stateclient.New(home, 0)
	if err != nil {
		t.Fatal(err)
	}
	go runner.zenttyPanesLoop(ctx, client)
	var raw []byte
	select {
	case raw = <-runner.sendCh:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("initial Zentty session set was not sent")
	}
	cancel()
	var message struct {
		Type       string   `json:"type"`
		SessionIDs []string `json:"sessionIds"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	if message.Type != "zentty_panes" || len(message.SessionIDs) != 1 || message.SessionIDs[0] != record.SessionID {
		t.Fatalf("companion message=%s", raw)
	}
	for _, secret := range []string{record.Token, record.PaneID, record.Socket} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("companion message leaked local pane data: %s", raw)
		}
	}
}

func TestDeliverPromptRejectsForeignToolAndScopedSession(t *testing.T) {
	runner := NewRunner(Config{Client: auth.ClientConfig{Name: "work"}})
	runner.sendCh = make(chan []byte, 2)
	for _, input := range []string{
		`{"type":"deliver_prompt","requestId":"r1","sessionId":"codex:thread","tool":"gemini","text":"must not run"}`,
		`{"type":"deliver_prompt","requestId":"r2","sessionId":"other/codex:thread","tool":"codex","text":"must not run"}`,
	} {
		runner.handleServerMessage([]byte(input))
		select {
		case raw := <-runner.sendCh:
			var got struct {
				Type      string `json:"type"`
				RequestID string `json:"requestId"`
				OK        bool   `json:"ok"`
				Reason    string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Type != "deliver_result" || got.OK || got.Reason == "" {
				t.Fatalf("response = %s", raw)
			}
		case <-time.After(time.Second):
			t.Fatal("rejection result was not sent")
		}
	}
}

func TestAsyncQuestionsRequestReturnsOnlyQuestionsFromOwnedRollout(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout.jsonl")
	rollout := `{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"q1","type":"agentMessage","delivery":"async","questions":[{"title":"Which route?","options":["Local","Remote"]}]}}}` + "\n"
	if err := os.WriteFile(path, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(Config{Client: auth.ClientConfig{Name: "work"}, TranscriptRoots: []string{root}})
	runner.sendCh = make(chan []byte, 1)
	runner.handleServerMessage([]byte(`{"type":"async_questions_request","requestId":"q1","sessionId":"work/codex:thread","client":"codex","transcriptPath":"` + path + `"}`))
	select {
	case raw := <-runner.sendCh:
		var got struct {
			Type           string                     `json:"type"`
			RequestID      string                     `json:"requestId"`
			SessionID      string                     `json:"sessionId"`
			AsyncQuestions []transcript.AsyncQuestion `json:"asyncQuestions"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Type != "async_questions_response" || got.RequestID != "q1" || got.SessionID != "work/codex:thread" || len(got.AsyncQuestions) != 1 || got.AsyncQuestions[0].Question != "Which route?" {
			t.Fatalf("response = %s", raw)
		}
		if strings.Contains(string(raw), path) || strings.Contains(string(raw), "item_completed") {
			t.Fatalf("response leaked the local path or rollout event: %s", raw)
		}
	case <-time.After(time.Second):
		t.Fatal("async question response was not sent")
	}
}

func TestInterruptRejectsForeignToolAndSlashID(t *testing.T) {
	runner := NewRunner(Config{Client: auth.ClientConfig{Name: "work"}})
	runner.sendCh = make(chan []byte, 2)
	for _, input := range []string{
		`{"type":"interrupt","requestId":"i1","sessionId":"codex:thread","tool":"gemini"}`,
		`{"type":"interrupt","requestId":"i2","sessionId":"other/codex:thread","tool":"codex"}`,
	} {
		runner.handleServerMessage([]byte(input))
		select {
		case raw := <-runner.sendCh:
			var got struct {
				Type   string `json:"type"`
				OK     bool   `json:"ok"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Type != "interrupt_result" || got.OK || got.Reason == "" {
				t.Fatalf("response=%s", raw)
			}
		case <-time.After(time.Second):
			t.Fatal("interrupt rejection response was not sent")
		}
	}
}

func TestDeliverPromptDoesNotBlockWebSocketMessageHandler(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nexec /bin/sleep 0.3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	runner := NewRunner(Config{Client: auth.ClientConfig{Name: "work"}})
	runner.sendCh = make(chan []byte, 1)
	started := time.Now()
	runner.handleServerMessage([]byte(`{"type":"deliver_prompt","requestId":"slow","sessionId":"codex:thread","tool":"codex","text":"prompt"}`))
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Fatalf("handleServerMessage blocked for %s", elapsed)
	}
	select {
	case raw := <-runner.sendCh:
		var got struct {
			Type      string `json:"type"`
			RequestID string `json:"requestId"`
			OK        bool   `json:"ok"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Type != "deliver_result" || got.RequestID != "slow" || !got.OK {
			t.Fatalf("response = %s", raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("delivery result was not sent")
	}
}

func TestDeliverPromptSupportsAntigravityIdlePane(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_OFFICE_HOME", home)
	cli := filepath.Join(home, "zentty")
	list := filepath.Join(home, "list.json")
	sent := filepath.Join(home, "sent")
	if err := os.WriteFile(list, []byte(`[{"id":"pn_12345678-1234-1234-1234-123456789abc","agentTool":"Antigravity","agentStatus":"idle"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1 $2\" = 'pane list' ]; then cat \"$LIST_JSON\"; elif [ \"$1 $2\" = 'pane send' ]; then touch \"$SENT\"; else exit 8; fi\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIST_JSON", list)
	t.Setenv("SENT", sent)
	if err := writeCompanionTestPane(zentty.PaneRecord{
		SessionID: "antigravity:conversation-2", Tool: "antigravity",
		PaneID:     "pn_12345678-1234-1234-1234-123456789abc",
		Token:      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Socket:     filepath.Join(home, "ipc", "zentty.sock"),
		WorklaneID: "wl_12345678-1234-1234-1234-123456789abc", CLI: cli,
	}); err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(Config{Client: auth.ClientConfig{Name: "work"}})
	runner.sendCh = make(chan []byte, 1)
	runner.handleServerMessage([]byte(`{"type":"deliver_prompt","requestId":"agy-1","sessionId":"antigravity:conversation-2","tool":"antigravity","text":"test"}`))
	select {
	case raw := <-runner.sendCh:
		var result struct {
			Type      string `json:"type"`
			RequestID string `json:"requestId"`
			OK        bool   `json:"ok"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if result.Type != "deliver_result" || result.RequestID != "agy-1" || !result.OK {
			t.Fatalf("deliver_result = %s", raw)
		}
	case <-time.After(time.Second):
		t.Fatal("companion did not return delivery result")
	}
	if _, err := os.Stat(sent); err != nil {
		t.Fatalf("companion did not send to the idle test pane: %v", err)
	}
}

var companionPaneRows = map[string]zentty.PaneRecord{}

func writeCompanionTestPane(p zentty.PaneRecord) error {
	zentty.SetPaneSource(&zentty.PaneSource{Get: func(id string) (zentty.PaneRecord, bool, error) { v, ok := companionPaneRows[id]; return v, ok, nil }, List: func() ([]zentty.PaneRecord, error) {
		out := []zentty.PaneRecord{}
		for _, v := range companionPaneRows {
			out = append(out, v)
		}
		return out, nil
	}, Put: func(v zentty.PaneRecord) error { companionPaneRows[v.SessionID] = v; return nil }, Delete: func(id string) error { delete(companionPaneRows, id); return nil }})
	return zentty.WritePane("", p)
}
