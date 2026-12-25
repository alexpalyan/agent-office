package hire

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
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

func TestRunAgentLifecycleGatesAgentUntilStartedHookSucceeds(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("start gate uses the Unix process model")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "agent-ran")
	agent := filepath.Join(dir, "agent")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nprintf ran > \"$AGENT_MARKER\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_MARKER", marker)
	wantErr := fmt.Errorf("record write failed")
	err := runAgentLifecycle(agent, nil, os.Environ(), func(int) error {
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("agent ran before start hook completed: %v", statErr)
		}
		return wantErr
	}, nil)
	if err != wantErr {
		t.Fatalf("runAgentLifecycle error=%v, want %v", err, wantErr)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("agent ran after start hook failed: %v", err)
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

func TestPreparePrivateAgentBinAndCleanup(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	target := filepath.Join(binDir, "codex-real")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := preparePrivateAgentBin(home, "0123456789abcdef0123456789abcdef", "codex", target)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("private dir mode=%v err=%v", info, err)
	}
	link := filepath.Join(dir, "codex")
	got, err := os.Readlink(link)
	if err != nil || got != target {
		t.Fatalf("private symlink=%q err=%v", got, err)
	}
	removePrivateAgentBin(home, "0123456789abcdef0123456789abcdef")
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("private dir remains after cleanup: %v", err)
	}
}

func TestPrepareAgentLaunchAddsOnlyPrivateBinToPath(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	target := filepath.Join(binDir, "codex-real")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := os.Getenv("PATH")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("ZENTTY_ALL_WRAPPER_BIN_DIRS", "")
	t.Setenv("ZENTTY_WRAPPER_BIN_DIRS", "")
	t.Setenv("ZENTTY_WRAPPER_BIN_DIR", "")
	program, _, extra, err := prepareAgentLaunch(home, "0123456789abcdef0123456789abcdef", launchFile{Agent: "codex", BinaryPath: target, Model: "default", Role: "role"})
	if err != nil {
		t.Fatal(err)
	}
	wantDir := privateAgentBinDir(home, "0123456789abcdef0123456789abcdef")
	if program != target {
		t.Fatalf("program=%q, want direct configured path %q (old PATH %q)", program, target, oldPath)
	}
	if extra["PATH"] != wantDir+string(os.PathListSeparator)+"/usr/bin:/bin" {
		t.Fatalf("PATH=%q", extra["PATH"])
	}
	if strings.Contains(extra["PATH"], binDir) {
		t.Fatalf("actual executable directory leaked into PATH: %q", extra["PATH"])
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
		var err error
		if home := os.Getenv("AGENT_OFFICE_SIGNAL_HOME"); home != "" {
			err = runTrackedAgentWithBootTime(home, "claude", os.Getenv("ZENTTY_WORKLANE_ID"), os.Getenv("ZENTTY_PANE_ID"), os.Args[0], []string{"-test.run=^TestRunAgentSignalHelper$"}, os.Environ(), func() (time.Time, error) {
				return time.Unix(1, 0).UTC(), nil
			}, "", nil)
		} else {
			err = runAgent(os.Args[0], []string{"-test.run=^TestRunAgentSignalHelper$"}, os.Environ())
		}
		if err != nil {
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

func TestRunTrackedAgentKeepsRecordAfterWrapperSIGINT(t *testing.T) {
	if testing.Short() || os.PathSeparator != '/' {
		t.Skip("Unix subprocess signal test")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "office")
	setupHireTestState(t, home)
	ready := filepath.Join(dir, "agent-ready")
	disposition := filepath.Join(dir, "agent-sigint-disposition")
	cli := filepath.Join(dir, "zentty")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunAgentSignalHelper$")
	cmd.Env = append(os.Environ(),
		"AGENT_OFFICE_SIGNAL_HELPER=wrapper",
		"AGENT_OFFICE_SIGNAL_HOME="+home,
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
		t.Fatalf("agent did not become ready: %v; output: %s", err, output.String())
	}
	var record hiredPaneRecord
	client, _ := hiredStateClient(home)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if stored, err := client.GetHired("pn_01234567-89ab-cdef-0123-456789abcdef"); err == nil {
			record = hiredFromState(stored)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if record.PID != cmd.Process.Pid || record.AgentPID <= 1 {
		t.Fatalf("wrapper record = %#v; output: %s", record, output.String())
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := client.GetHired("pn_01234567-89ab-cdef-0123-456789abcdef"); err != nil {
		t.Fatalf("SIGINT removed live agent record: %v", err)
	}
	if err := syscall.Kill(record.AgentPID, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("wrapper exit: %v; output: %s", err, output.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tracked wrapper did not exit after its child")
	}
	if _, err := client.GetHired("pn_01234567-89ab-cdef-0123-456789abcdef"); err == nil {
		t.Fatal("record remains in server after agent exit")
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
