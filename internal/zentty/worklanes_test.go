package zentty

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testLane1 = "wl_01234567-89ab-cdef-0123-456789abcdef"
const testLane2 = "wl_11234567-89ab-cdef-0123-456789abcdef"
const testLanePane1 = "pn_01234567-89ab-cdef-0123-456789abcdef"
const testLanePane2 = "pn_11234567-89ab-cdef-0123-456789abcdef"

func TestWorklaneCatalogMultipleSocketsOrderNamesAndMove(t *testing.T) {
	SetPaneSource(newMemoryPaneStore().source())
	t.Cleanup(func() { SetPaneSource(nil) })
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	baseA := shortTestDir(t)
	baseB := shortTestDir(t)
	listenerA := listenTestSocket(t, filepath.Join(baseA, "zentty.sock"))
	listenerB := listenTestSocket(t, filepath.Join(baseB, "zentty.sock"))
	defer listenerA.Close()
	defer listenerB.Close()
	cliA := fakeZentty(t, `[{"id":"`+testLane1+`","order":2,"isFocused":false,"focusedPaneID":"`+testLanePane1+`","paneCount":1,"windowID":"window-b"}]`, `[{"id":"`+testLanePane1+`","worklaneID":"`+testLane1+`","title":"✳ Build","workingDirectory":"/private/project-alpha"}]`, `[{"id":"window-b","order":2}]`, false)
	cliB := fakeZentty(t, `[{"id":"`+testLane2+`","order":1,"isFocused":true,"focusedPaneID":"`+testLanePane2+`","paneCount":1,"windowID":"window-a"}]`, `[{"id":"`+testLanePane2+`","worklaneID":"`+testLane2+`","title":"Claude","workingDirectory":"/private/project-beta"}]`, `[{"id":"window-a","order":1}]`, false)
	writeCatalogTestPane(t, home, "session-a", testLanePane1, testLane1, listenerA.Addr().String(), cliA)
	writeCatalogTestPane(t, home, "session-b", testLanePane2, testLane2, listenerB.Addr().String(), cliB)

	catalog := NewWorklaneCatalog(home, func(string) (string, error) { return "", os.ErrNotExist })
	if !catalog.Refresh(context.Background()) {
		t.Fatal("initial refresh did not publish")
	}
	rooms := catalog.Snapshot()
	if len(rooms) != 2 || rooms[0].ID != testLane2 || rooms[1].ID != testLane1 {
		t.Fatalf("window/order sort = %#v", rooms)
	}
	if rooms[0].Room != "Claude · project-beta" || rooms[1].Room != "Build · project-alpha" {
		t.Fatalf("room names = %#v", rooms)
	}
	if got := catalog.SessionAssociations(); got["session-a"] != testLane1 || got["session-b"] != testLane2 {
		t.Fatalf("session associations = %#v", got)
	}

	// A live pane that moves updates the association even though its hook record
	// still contains the original Worklane ID.
	writeCLI(t, cliA, `[{"id":"`+testLane1+`","order":2,"isFocused":false,"focusedPaneID":"`+testLanePane1+`","paneCount":1,"windowID":"window-b"}]`, `[{"id":"`+testLanePane1+`","worklaneID":"`+testLane2+`","title":"Build","workingDirectory":"/private/project-alpha"}]`, `[{"id":"window-b","order":2}]`, false)
	if !catalog.Refresh(context.Background()) {
		t.Fatal("pane move did not publish")
	}
	if got := catalog.SessionAssociations()["session-a"]; got != testLane2 {
		t.Fatalf("moved session Worklane = %q", got)
	}
}

func TestWorklaneCatalogUnavailableSocketDropsRoomsAndAssociation(t *testing.T) {
	SetPaneSource(newMemoryPaneStore().source())
	t.Cleanup(func() { SetPaneSource(nil) })
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	listener := listenTestSocket(t, filepath.Join(shortTestDir(t), "zentty.sock"))
	defer listener.Close()
	cli := fakeZentty(t, `[{"id":"`+testLane1+`","order":1,"isFocused":true,"focusedPaneID":"`+testLanePane1+`","paneCount":1}]`, `[{"id":"`+testLanePane1+`","worklaneID":"`+testLane1+`","title":"Agent","workingDirectory":"/tmp/sample"}]`, "[]", false)
	writeCatalogTestPane(t, home, "session-a", testLanePane1, testLane1, listener.Addr().String(), cli)
	catalog := NewWorklaneCatalog(home, func(string) (string, error) { return "", os.ErrNotExist })
	catalog.Refresh(context.Background())
	if !catalog.Has(testLane1) {
		t.Fatal("expected lane before socket failure")
	}
	writeCLI(t, cli, "[]", "[]", "[]", true)
	if !catalog.Refresh(context.Background()) {
		t.Fatal("socket failure did not publish removal")
	}
	if len(catalog.Snapshot()) != 0 || len(catalog.SessionAssociations()) != 0 {
		t.Fatalf("unavailable socket was retained: %#v %#v", catalog.Snapshot(), catalog.SessionAssociations())
	}
}

func TestWorklaneCatalogOmitsSocketAndDirectoryFromJSON(t *testing.T) {
	room := Worklane{ID: testLane1, Order: 1, IsFocused: true, Room: "Build · project-alpha", PaneCount: 2, windowID: "private-window"}
	data, err := json.Marshal(room)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"zentty.sock", "/private", "private-window", "controlToken", "token"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("worklane JSON leaked %q: %s", secret, data)
		}
	}
	if !strings.Contains(string(data), "project-alpha") {
		t.Fatalf("folder basename missing: %s", data)
	}
}

func TestWorklaneRoomNameFallsBackToWorklaneOrder(t *testing.T) {
	cli := fakeZentty(t, `[{"id":"`+testLane1+`","order":5,"focusedPaneID":"`+testLanePane1+`"}]`, `[{"id":"`+testLanePane1+`","worklaneID":"`+testLane1+`","workingDirectory":"/tmp/fallback"}]`, "[]", false)
	rooms, _, err := querySocket(context.Background(), cli, "/tmp/zentty.sock")
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 1 || rooms[0].Room != "Worklane 5 · fallback" || rooms[0].PaneCount != 1 {
		t.Fatalf("fallback room = %#v", rooms)
	}
}

func listenTestSocket(t *testing.T, path string) net.Listener {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

func shortTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func fakeZentty(t *testing.T, lanes, panes, windows string, fail bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zentty")
	writeCLI(t, path, lanes, panes, windows, fail)
	return path
}

func writeCLI(t *testing.T, path, lanes, panes, windows string, fail bool) {
	t.Helper()
	status := "0"
	if fail {
		status = "1"
	}
	body := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"worklane\" ]; then printf '%%s' '%s'; elif [ \"$3\" = \"windows\" ]; then printf '%%s' '%s'; else printf '%%s' '%s'; fi\nexit %s\n", lanes, windows, panes, status)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeCatalogTestPane(t *testing.T, home, session, pane, lane, socket, cli string) {
	t.Helper()
	err := WritePane(home, PaneRecord{SessionID: session, Tool: "claude", PaneID: pane, Token: strings.Repeat("a", 64), Socket: socket, WorklaneID: lane, CLI: cli})
	if err != nil {
		t.Fatal(err)
	}
}
