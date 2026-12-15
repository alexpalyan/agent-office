package hire

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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

func TestFindAgentExecutablePrefersZenttyWrapperDirectories(t *testing.T) {
	root := t.TempDir()
	wrapperRoot := filepath.Join(root, "wrappers")
	agentDir := filepath.Join(wrapperRoot, "codex")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(agentDir, "codex")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(root, "path-codex")
	lookups := 0
	got, err := findAgentExecutable("codex", []string{"ZENTTY_ALL_WRAPPER_BIN_DIRS=" + wrapperRoot}, func(name string) (string, error) { lookups++; return fallback, nil })
	if err != nil || got != wrapper || lookups != 0 {
		t.Fatalf("wrapped executable=%q err=%v PATH lookups=%d", got, err, lookups)
	}
}

func TestFindAgentExecutableFallsBackToPath(t *testing.T) {
	fallback := "/path/codex"
	lookups := 0
	got, err := findAgentExecutable("codex", []string{"ZENTTY_WRAPPER_BIN_DIRS=/not/a/wrapper"}, func(name string) (string, error) {
		lookups++
		if name != "codex" {
			t.Fatalf("lookup name=%q", name)
		}
		return fallback, nil
	})
	if err != nil || got != fallback || lookups != 1 {
		t.Fatalf("fallback executable=%q err=%v lookups=%d", got, err, lookups)
	}
}

// TestRunAgentSignalHelper runs in subprocesses so the test can signal a whole
// foreground process group without affecting the go test process.
func TestRunAgentSignalHelper(t *testing.T) {
	switch os.Getenv("AGENT_OFFICE_SIGNAL_HELPER") {
	case "wrapper":
		if err := os.Setenv("AGENT_OFFICE_SIGNAL_HELPER", "child"); err != nil {
			t.Fatal(err)
		}
		if err := runAgent(os.Args[0], []string{"-test.run=^TestRunAgentSignalHelper$"}, os.Environ()); err != nil {
			t.Errorf("runAgent: %v", err)
		}
	case "child":
		disposition := fmt.Sprintf("SIGINT ignored=%t SIGQUIT ignored=%t", signal.Ignored(os.Interrupt), signal.Ignored(syscall.SIGQUIT))
		if err := os.WriteFile(os.Getenv("AGENT_OFFICE_SIGNAL_DISPOSITION"), []byte(disposition), 0o600); err != nil {
			t.Fatal(err)
		}
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt)
		defer signal.Stop(signals)
		if err := os.WriteFile(os.Getenv("AGENT_OFFICE_SIGNAL_READY"), []byte("ready"), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case <-signals:
		case <-time.After(5 * time.Second):
			t.Fatal("child did not receive SIGINT")
		}
	}
}

func TestRunAgentForwardsForegroundInterruptAndClosesPane(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess signal test")
	}
	dir := t.TempDir()
	ready := filepath.Join(dir, "agent-ready")
	disposition := filepath.Join(dir, "agent-sigint-disposition")
	closed := filepath.Join(dir, "pane-closed")
	cli := filepath.Join(dir, "zentty")
	script := fmt.Sprintf("#!/bin/sh\nprintf closed > %q\n", closed)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunAgentSignalHelper$")
	cmd.Env = append(os.Environ(),
		"AGENT_OFFICE_SIGNAL_HELPER=wrapper",
		"AGENT_OFFICE_SIGNAL_READY="+ready,
		"AGENT_OFFICE_SIGNAL_DISPOSITION="+disposition,
		"ZENTTY_CLI_BIN="+cli,
		"ZENTTY_PANE_ID=pn_01234567-89ab-cdef-0123-456789abcdef",
		"ZENTTY_PANE_TOKEN=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"ZENTTY_WORKLANE_ID=wl_01234567-89ab-cdef-0123-456789abcdef",
		"ZENTTY_INSTANCE_SOCKET="+filepath.Join(dir, "zentty.sock"),
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(ready); err != nil {
		t.Fatalf("child did not become ready: %v; output: %s", err, output.String())
	}
	if data, err := os.ReadFile(disposition); err != nil {
		t.Fatalf("child did not report its SIGINT disposition: %v", err)
	} else if !bytes.Contains(data, []byte("SIGINT ignored=false")) || !bytes.Contains(data, []byte("SIGQUIT ignored=false")) {
		t.Fatalf("child inherited an ignored terminal signal: %q", data)
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("wrapper failed after child handled SIGINT: %v; output: %s", err, output.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wrapper did not finish after child handled SIGINT")
	}
	if _, err := os.Stat(closed); err != nil {
		t.Fatalf("pane was not closed after child handled SIGINT: %v", err)
	}
}
