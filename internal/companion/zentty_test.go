package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestZenttyPanesLoopSendsOnlySessionIDsInitially(t *testing.T) {
	home := t.TempDir()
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
	if err := zentty.WritePane(home, record); err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(Config{HomeDir: home})
	runner.sendCh = make(chan []byte, 2)
	ctx, cancel := context.WithCancel(context.Background())
	go runner.zenttyPanesLoop(ctx)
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
