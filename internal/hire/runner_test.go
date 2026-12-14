package hire

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunAgentClosesOwnPaneOnlyAfterSuccessfulExit(t *testing.T) {
	dir := t.TempDir()
	closeMarker := filepath.Join(dir, "close-called")
	closeCLI := filepath.Join(dir, "zentty")
	if err := os.WriteFile(closeCLI, []byte("#!/bin/sh\nprintf called > \""+closeMarker+"\"\nexit \"${CLOSE_STATUS:-0}\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(dir, "agent")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nexit \"${AGENT_STATUS:-0}\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZENTTY_CLI_BIN", closeCLI)
	t.Setenv("ZENTTY_PANE_ID", "pn_01234567-89ab-cdef-0123-456789abcdef")
	t.Setenv("ZENTTY_PANE_TOKEN", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("ZENTTY_WORKLANE_ID", "wl_01234567-89ab-cdef-0123-456789abcdef")
	t.Setenv("ZENTTY_INSTANCE_SOCKET", filepath.Join(dir, "zentty.sock"))
	t.Setenv("AGENT_STATUS", "0")
	t.Setenv("CLOSE_STATUS", "0")
	if err := runAgent(agent, nil, os.Environ()); err != nil {
		t.Fatalf("successful agent: %v", err)
	}
	if _, err := os.Stat(closeMarker); err != nil {
		t.Fatalf("successful agent did not close pane: %v", err)
	}
	if err := os.Remove(closeMarker); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_STATUS", "7")
	if err := runAgent(agent, nil, os.Environ()); err == nil {
		t.Fatal("failed agent returned success")
	}
	if _, err := os.Stat(closeMarker); !os.IsNotExist(err) {
		t.Fatalf("failed agent closed pane: stat error %v", err)
	}
}

func TestAgentExitCommands(t *testing.T) {
	for agent, want := range map[string]string{"claude": "/exit", "codex": "/exit", "agy": "/exit", "gemini": "/quit"} {
		if got := agentExitCommand(agent); got != want {
			t.Errorf("%s command = %q, want %q", agent, got, want)
		}
	}
	if got := agentExitCommand("unknown"); got != "" {
		t.Fatalf("unknown agent command = %q", got)
	}
}
