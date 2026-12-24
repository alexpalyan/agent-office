package hire

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseCLIArgsAndStdin(t *testing.T) {
	got, err := ParseCLIArgs([]string{"-a", "codex", "-m", "default", "-r", "developer", "-"}, strings.NewReader("do this\n"))
	if err != nil || got.Agent != "codex" || got.Task != "do this" {
		t.Fatalf("got %#v, %v", got, err)
	}
	got, err = ParseCLIArgs([]string{"--list"}, bytes.NewBuffer(nil))
	if err != nil || !got.List {
		t.Fatalf("list: %#v, %v", got, err)
	}
	got, err = ParseCLIArgs([]string{"--bin", "/tmp/custom-codex", "task"}, bytes.NewBuffer(nil))
	if err != nil || got.Bin != "/tmp/custom-codex" || got.Task != "task" {
		t.Fatalf("bin option: %#v, %v", got, err)
	}
	if _, err := ParseCLIArgs(nil, bytes.NewBuffer(nil)); err == nil {
		t.Fatal("missing task accepted")
	}
	got, err = ParseCLIArgs([]string{"-h"}, bytes.NewBuffer(nil))
	if err != nil || !got.Help || !strings.Contains(CLIHelp(), "Usage: agent-office hire") || !strings.Contains(CLIHelp(), "exit code 3") || !strings.Contains(CLIHelp(), "shell commands still ask") {
		t.Fatalf("help: %#v, %v", got, err)
	}
}

func TestStartLocalInvalidAgentBinFailsBeforeSplit(t *testing.T) {
	home := t.TempDir()
	splits := 0
	s := NewService(home, "/bin/agent-office", 3434, Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Split:    func(context.Context, string, []string, []string) error { splits++; return nil },
	})
	req := Request{Agent: "codex", Model: "default", Role: "developer", Task: "hello"}
	_, err := s.StartLocal(context.Background(), req, t.TempDir(), "", []string{"AGENT_OFFICE_CODEX_BIN=relative/codex"})
	if err == nil || !strings.Contains(err.Error(), "invalid-agent-bin") || !strings.Contains(err.Error(), "AGENT_OFFICE_CODEX_BIN") || !strings.Contains(err.Error(), "relative/codex") {
		t.Fatalf("invalid override error=%v", err)
	}
	if splits != 0 {
		t.Fatalf("opened %d panes for invalid binary", splits)
	}
}

func TestValidateRequestAgentBinOverrideWinsAndIsPersisted(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	configured := filepath.Join(binDir, "codex-configured")
	override := filepath.Join(binDir, "codex-override")
	for _, path := range []string{configured, override} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s := NewService(home, "/bin/agent-office", 3434, Dependencies{LookPath: func(name string) (string, error) { return "/bin/" + name, nil }})
	req := Request{Agent: "codex", Model: "default", Role: "developer", Task: "hello"}
	spec, _, _, err := s.validateRequestWithEnv(req, []string{"AGENT_OFFICE_CODEX_BIN=" + configured})
	if err != nil || spec.launchBinary != configured {
		t.Fatalf("environment binary persisted as %q, err %v", spec.launchBinary, err)
	}
	s.deps.AgentBinOverrides = map[string]string{"codex": override}
	spec, _, _, err = s.validateRequestWithEnv(req, []string{"AGENT_OFFICE_CODEX_BIN=" + configured})
	if err != nil || spec.launchBinary != override {
		t.Fatalf("override binary persisted as %q, err %v", spec.launchBinary, err)
	}
}

func TestValidateWorkingDirectoryAndTitle(t *testing.T) {
	dir := t.TempDir()
	if got, err := ValidateWorkingDirectory("relative", dir); err == nil || got != "" || err.Error() != "working-directory-not-absolute" {
		t.Fatalf("relative path result %q, %v", got, err)
	}
	if _, err := ValidateWorkingDirectory(filepath.Join(dir, "missing"), dir); err == nil || err.Error() != "working-directory-not-found" {
		t.Fatalf("missing path: %v", err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateWorkingDirectory(file, dir); err == nil || err.Error() != "working-directory-not-a-directory" {
		t.Fatalf("file path result: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateWorkingDirectory(link, dir); err == nil {
		t.Fatal("symlink to file accepted")
	}
	if os.Getuid() == 0 {
		foreign := filepath.Join(dir, "foreign")
		if err := os.Mkdir(foreign, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(foreign, os.Getuid()+1, -1); err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateWorkingDirectory(foreign, dir); err == nil || err.Error() != "working-directory-not-owned" {
			t.Fatalf("foreign owner: %v", err)
		}
	}
	if got, err := ValidateWorkingDirectory("", dir); err != nil || got != dir {
		resolved, _ := filepath.EvalSymlinks(dir)
		if err != nil || got != resolved {
			t.Fatalf("default cwd %q, %v", got, err)
		}
	}
	if got, err := ValidateTitle("  desk  "); err != nil || got != "desk" {
		t.Fatalf("title %q %v", got, err)
	}
	if _, err := ValidateTitle(strings.Repeat("x", 81)); err == nil {
		t.Fatal("long title accepted")
	}
	if _, err := ValidateTitle("bad\nname"); err == nil {
		t.Fatal("control title accepted")
	}
	if _, err := ValidateTitle("--clear"); err == nil {
		t.Fatal("flag-like title accepted")
	}
}

func TestWaitForLocalReadyFailureRemovesLaunchAndReady(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ctx     func() (context.Context, context.CancelFunc)
		timeout time.Duration
	}{
		{name: "timeout", ctx: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, timeout: 15 * time.Millisecond},
		{name: "context", ctx: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, timeout: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			id := strings.Repeat("b", 32)
			if err := WriteLegacyLaunch(home, id, launchFile{Agent: "claude", Model: "default", Effort: "default", Role: "role", CreatedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			ready := filepath.Join(home, "hire", id+".ready")
			if err := os.WriteFile(ready, []byte("bad-pane\n"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := tc.ctx()
			if tc.name == "context" {
				cancel()
			}
			defer cancel()
			if _, err := waitForLegacyReady(ctx, home, id, "wl_01234567-89ab-cdef-0123-456789abcdef", tc.timeout); err == nil || err.Error() != "launch-timeout" {
				t.Fatalf("wait result: %v", err)
			}
			for _, path := range []string{filepath.Join(home, "hire", id+".json"), ready} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("left %s after failed wait: %v", filepath.Base(path), err)
				}
			}
		})
	}
}

func TestStartLocalUsesSplitStubAndReadyFile(t *testing.T) {
	home := t.TempDir()
	setupHireTestState(t, home)
	cwd := t.TempDir()
	socketDir, err := os.MkdirTemp("/tmp", "ao-")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(socketDir, "zentty.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	const pane = "pn_01234567-89ab-cdef-0123-456789abcdef"
	const wl = "wl_01234567-89ab-cdef-0123-456789abcdef"
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var splitArgs []string
	var captured launchFile
	s := NewService(home, "/bin/agent-office", 3434, Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Now:      func() time.Time { return time.Now() },
		Split: func(_ context.Context, _ string, _ []string, args []string) error {
			splitArgs = append([]string(nil), args...)
			id := args[len(args)-1]
			client, _ := hiredStateClient(home)
			stored, err := client.ClaimLaunch(id)
			if err != nil {
				return err
			}
			captured, err = launchFromState(stored)
			if err != nil {
				return err
			}
			return client.ReadyLaunch(id, "pn_abcdef01-2345-6789-abcd-ef0123456789")
		},
	})
	req := Request{Agent: "claude", Model: "default", Effort: "default", Role: "developer", Task: "hello", WorklaneID: wl}
	started, err := s.StartLocal(context.Background(), req, cwd, "Worker", []string{"ZENTTY_PANE_ID=" + pane, "ZENTTY_PANE_TOKEN=" + token, "ZENTTY_WORKLANE_ID=" + wl, "ZENTTY_INSTANCE_SOCKET=" + socket})
	if err != nil {
		t.Fatal(err)
	}
	if started.PaneID != "pn_abcdef01-2345-6789-abcd-ef0123456789" || started.WorklaneID != wl {
		t.Fatalf("started %#v", started)
	}
	if len(splitArgs) < 12 || splitArgs[0] != "split" || splitArgs[1] != "right" || splitArgs[len(splitArgs)-3] != "--port" || splitArgs[len(splitArgs)-1] != started.LaunchID {
		t.Fatalf("split args %q", splitArgs)
	}
	if captured.CWD != cwd || captured.Title != "Worker" || !reflect.DeepEqual(captured.AgentArgs, []string{"--permission-mode", "acceptEdits"}) {
		t.Fatalf("local launch missing cwd/title: %#v", captured)
	}
	for _, dir := range []string{filepath.Join(home, "hire"), filepath.Join(home, "hired")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("legacy launch directory %q exists: %v", dir, err)
		}
	}
}

func TestStartLocalRejectsHiredAndMissingZentty(t *testing.T) {
	home := t.TempDir()
	svc := NewService(home, "/bin/office", 3434, Dependencies{LookPath: func(n string) (string, error) { return "/bin/" + n, nil }})
	req := Request{Agent: "claude", Model: "default", Effort: "default", Role: "developer", Task: "task"}
	if _, err := svc.StartLocal(context.Background(), req, t.TempDir(), "", []string{"AGENT_OFFICE_HIRED=1"}); err == nil || err.Error() != "hired-cannot-hire" {
		t.Fatalf("hired recursion: %v", err)
	}
	if _, err := svc.StartLocal(context.Background(), req, t.TempDir(), "", nil); err == nil || err.Error() != "not-in-zentty" {
		t.Fatalf("missing identity: %v", err)
	}
}

func TestRunLocalChangesDirectorySetsHiredAndRenames(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	home := t.TempDir()
	setupHireTestState(t, home)
	cwd := t.TempDir()
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "agent.log")
	cliLog := filepath.Join(t.TempDir(), "zentty.log")
	agent := filepath.Join(binDir, "claude")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nprintf '%s|%s' \"$AGENT_OFFICE_HIRED\" \"$PWD\" > \"$AGENT_TEST_LOG\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(binDir, "zentty")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nprintf 'args=%s|pane=%s|token=%s|socket=%s\\n' \"$*\" \"$ZENTTY_PANE_ID\" \"$ZENTTY_PANE_TOKEN\" \"$ZENTTY_INSTANCE_SOCKET\" >> \"$ZENTTY_TEST_LOG\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	if err := writePaneLaunchForTest(t, home, id, launchFile{Agent: "claude", Model: "default", Effort: "default", Role: "developer role", Task: "work", CWD: cwd, Title: "Worker", CreatedAt: time.Now().UTC()}, "wl_01234567-89ab-cdef-0123-456789abcdef"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("ZENTTY_ALL_WRAPPER_BIN_DIRS", "")
	t.Setenv("ZENTTY_WRAPPER_BIN_DIRS", "")
	t.Setenv("ZENTTY_WRAPPER_BIN_DIR", "")
	t.Setenv("AGENT_TEST_LOG", logPath)
	t.Setenv("ZENTTY_TEST_LOG", cliLog)
	t.Setenv("ZENTTY_CLI_BIN", cli)
	t.Setenv("ZENTTY_PANE_ID", "pn_01234567-89ab-cdef-0123-456789abcdef")
	t.Setenv("ZENTTY_PANE_TOKEN", strings.Repeat("a", 64))
	t.Setenv("ZENTTY_WORKLANE_ID", "wl_01234567-89ab-cdef-0123-456789abcdef")
	t.Setenv("ZENTTY_INSTANCE_SOCKET", "/tmp/test-zentty.sock")
	if err := RunLocal(home, id); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	resolvedCWD, _ := filepath.EvalSymlinks(cwd)
	if string(got) != "1|"+resolvedCWD {
		t.Fatalf("agent env/cwd %q", got)
	}
	renames, err := os.ReadFile(cliLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(renames), "args=pane rename Worker|pane=pn_01234567-89ab-cdef-0123-456789abcdef|token="+strings.Repeat("a", 64)+"|socket=/tmp/test-zentty.sock") || !strings.Contains(string(renames), "args=pane close") {
		t.Fatalf("rename/close calls %q", renames)
	}
	for _, dir := range []string{filepath.Join(home, "hire"), filepath.Join(home, "hired")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("legacy launch directory %q exists: %v", dir, err)
		}
	}
}
