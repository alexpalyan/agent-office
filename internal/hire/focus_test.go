package hire

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestRoomCaptionUsesWorklaneTitleThenFocusedPaneTitle(t *testing.T) {
	if got := roomCaption("Розподіл ролей", 4, "✳ інша панель", "/home/project/office"); got != "Розподіл ролей · office" {
		t.Fatalf("renamed worklane caption = %q", got)
	}
	if got := roomCaption("", 4, "✳ Розподіл ролей у Worklane", "/home/project/office"); got != "Розподіл ролей у Worklane · office" {
		t.Fatalf("focused pane caption = %q", got)
	}
}

func TestFindWorklaneUsesPaneFromExplicitUnfocusedWorklane(t *testing.T) {
	defer zentty.SetPaneSource(nil)
	const lane = "wl_01234567-89ab-cdef-0123-456789abcdef"
	const pane = "pn_01234567-89ab-cdef-0123-456789abcdef"
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	socketDir, err := os.MkdirTemp("/tmp", "hw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket, err := net.Listen("unix", filepath.Join(socketDir, "zentty.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	cliDir := t.TempDir()
	cli := filepath.Join(cliDir, "zentty")
	output := "#!/bin/sh\nif [ \"$1\" = \"worklane\" ]; then printf '%s' '[{\"id\":\"" + lane + "\",\"order\":2,\"isFocused\":false,\"focusedPaneID\":\"" + pane + "\",\"title\":\"Review\"}]'; else printf '%s' '[{\"id\":\"" + pane + "\",\"worklaneID\":\"" + lane + "\",\"isFocused\":false,\"title\":\"Claude\",\"workingDirectory\":\"/tmp/project\",\"controlToken\":\"" + strings.Repeat("b", 64) + "\"}]'; fi\n"
	if err := os.WriteFile(cli, []byte(output), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeTestPaneSource(home, zentty.PaneRecord{SessionID: "session-1", Tool: "claude", PaneID: pane, Token: strings.Repeat("a", 64), Socket: socket.Addr().String(), WorklaneID: lane, CLI: cli}); err != nil {
		t.Fatal(err)
	}

	focus, err := FindWorklane(context.Background(), home, lane, func(string) (string, error) { return cli, nil })
	if err != nil {
		t.Fatal(err)
	}
	if focus.WorklaneID != lane || focus.PaneID != pane || focus.PaneToken != strings.Repeat("b", 64) || focus.Room != "Review · project" {
		t.Fatalf("explicit lane focus = %#v", focus)
	}
}

func TestRoomCaptionFallsBackToWorklaneOrderAndTruncatesPaneTitle(t *testing.T) {
	if got := roomCaption("", 7, "✳ ", "/home/project"); got != "Worklane 7 · project" {
		t.Fatalf("order fallback caption = %q", got)
	}
	caption := roomCaption("", 0, "✳ "+strings.Repeat("x", 70), "/home/project")
	name := strings.SplitN(caption, " · ", 2)[0]
	if len([]rune(name)) != 60 || !strings.HasSuffix(name, "…") {
		t.Fatalf("truncated title = %q (%d runes)", name, len([]rune(name)))
	}
}

func TestWorklaneListTitleTakesPrecedence(t *testing.T) {
	var worklane worklaneEntry
	if err := json.Unmarshal([]byte(`{"id":"wl_01234567-89ab-cdef-0123-456789abcdef","title":"Renamed room","order":4}`), &worklane); err != nil {
		t.Fatal(err)
	}
	if got := roomCaption(worklane.Title, worklane.Order, "✳ Pane title", "/tmp/office"); got != "Renamed room · office" {
		t.Fatalf("renamed room = %q", got)
	}
}
