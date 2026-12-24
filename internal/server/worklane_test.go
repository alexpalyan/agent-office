package server

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestHookSessionStartedGetsExistingWorklaneAssociation(t *testing.T) {
	home := t.TempDir()
	socketDir, err := os.MkdirTemp("/tmp", "wl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socketPath := filepath.Join(socketDir, "zentty.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	laneID := "wl_01234567-89ab-cdef-0123-456789abcdef"
	paneClaude := "pn_01234567-89ab-cdef-0123-456789abcdef"
	paneCodex := "pn_11234567-89ab-cdef-0123-456789abcdef"
	cli := filepath.Join(home, "zentty")
	cliBody := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = worklane ]; then printf '%%s' '[{\"id\":\"%s\",\"order\":1,\"isFocused\":true,\"focusedPaneID\":\"%s\",\"paneCount\":2}]'; elif [ \"$3\" = windows ]; then printf '%%s' '[]'; else printf '%%s' '[{\"id\":\"%s\",\"worklaneID\":\"%s\"},{\"id\":\"%s\",\"worklaneID\":\"%s\"}]'; fi\n", laneID, paneClaude, paneClaude, laneID, paneCodex, laneID)
	if err := os.WriteFile(cli, []byte(cliBody), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, record := range []zentty.PaneRecord{
		{SessionID: "hook-session", Tool: "claude", PaneID: paneClaude, Token: strings.Repeat("a", 64), Socket: socketPath, WorklaneID: laneID, CLI: cli},
		{SessionID: "codex:thread-id", Tool: "codex", PaneID: paneCodex, Token: strings.Repeat("b", 64), Socket: socketPath, WorklaneID: laneID, CLI: cli},
	} {
		if err := writeTestPaneSource(home, record); err != nil {
			t.Fatal(err)
		}
	}
	catalog := zentty.NewWorklaneCatalog(home, func(string) (string, error) { return cli, nil })
	if !catalog.Refresh(context.Background()) || catalog.SessionAssociations()["hook-session"] != laneID || catalog.SessionAssociations()["codex:thread-id"] != laneID {
		t.Fatalf("catalog associations = %#v", catalog.SessionAssociations())
	}

	var events []any
	office := state.NewOffice(120, nil, nil, func(event any) { events = append(events, event) })
	srv := New(config.Runtime{Host: "127.0.0.1", Port: 3334, HomeDir: home}, nil, Options{Office: office, Worklanes: catalog})
	for _, sid := range []string{"hook-session", "codex:thread-id"} {
		body := `{"type":"session_turn_end","sessionId":"` + sid + `","text":"done"}`
		request := httptest.NewRequest("POST", "http://127.0.0.1/event", strings.NewReader(body))
		response := httptest.NewRecorder()
		srv.handleEvent(response, request, []byte(body))
		if response.Code != 200 {
			t.Fatalf("session_started %s: status=%d body=%s", sid, response.Code, response.Body.String())
		}
		var associated bool
		for _, session := range office.SessionsList(false) {
			if session.ID == sid && session.WorklaneID == laneID {
				associated = true
			}
		}
		if !associated {
			t.Fatalf("session %s did not inherit Worklane %s", sid, laneID)
		}
		var published map[string]any
		for _, event := range events {
			candidate := event.(map[string]any)
			if candidate["type"] == "session_started" && candidate["sessionId"] == sid {
				published = candidate
			}
		}
		if published == nil || published["worklaneId"] != laneID {
			t.Fatalf("touch-created session_started event omitted Worklane: %#v", events)
		}
	}
	snapshot := office.BuildSnapshot(true, "")
	for _, session := range snapshot["sessions"].([]state.Session) {
		if session.ID == "codex:thread-id" && session.WorklaneID == laneID {
			return
		}
	}
	t.Fatal("trusted snapshot omitted Codex Worklane association")
}
