package hire

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/statedb"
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

func TestParseHireResumeArguments(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want CLIOptions
		fail string
	}{
		{name: "latest", args: []string{"--resume"}, want: CLIOptions{Agent: "claude", Model: "default", Effort: "default", Resume: true}},
		{name: "short task after latest", args: []string{"--resume", "continue"}, want: CLIOptions{Agent: "claude", Model: "default", Effort: "default", Resume: true, Task: "continue"}},
		{name: "prefixed codex and task", args: []string{"--resume", "codex:01234567-89ab-cdef-0123-456789abcdef", "continue this"}, want: CLIOptions{Agent: "codex", Model: "default", Effort: "default", Resume: true, ResumeSession: "codex:01234567-89ab-cdef-0123-456789abcdef", Task: "continue this"}},
		{name: "native agy id", args: []string{"-a", "agy", "--resume=01234567-89ab-cdef-0123-456789abcdef"}, want: CLIOptions{Agent: "agy", Model: "default", Effort: "default", Resume: true, AgentExplicit: true, ResumeSession: "antigravity:01234567-89ab-cdef-0123-456789abcdef"}},
		{name: "task after latest", args: []string{"--resume", "Implement the fix"}, want: CLIOptions{Agent: "claude", Model: "default", Effort: "default", Resume: true, Task: "Implement the fix"}},
		{name: "prefix conflict", args: []string{"-a", "codex", "--resume", "claude:01234567-89ab-cdef-0123-456789abcdef"}, fail: "resume-agent-mismatch"},
		{name: "invalid id", args: []string{"--resume=bad"}, fail: "invalid-session-id"},
		{name: "gemini unsupported", args: []string{"-a", "gemini", "--resume"}, fail: "resume-unsupported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseCLIArgs(tc.args, strings.NewReader(""))
			if tc.fail != "" {
				if err == nil || err.Error() != tc.fail {
					t.Fatalf("error=%v, want %s", err, tc.fail)
				}
				return
			}
			if err != nil || got.Agent != tc.want.Agent || got.Model != tc.want.Model || got.Effort != tc.want.Effort || got.Resume != tc.want.Resume || got.AgentExplicit != tc.want.AgentExplicit || got.ResumeSession != tc.want.ResumeSession || got.Task != tc.want.Task {
				t.Fatalf("parsed=%#v err=%v, want %#v", got, err, tc.want)
			}
		})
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
	spec, _, _, _, err := s.validateRequestWithEnv(req, []string{"AGENT_OFFICE_CODEX_BIN=" + configured})
	if err != nil || spec.launchBinary != configured {
		t.Fatalf("environment binary persisted as %q, err %v", spec.launchBinary, err)
	}
	s.deps.AgentBinOverrides = map[string]string{"codex": override}
	spec, _, _, _, err = s.validateRequestWithEnv(req, []string{"AGENT_OFFICE_CODEX_BIN=" + configured})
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
	if len(splitArgs) < 12 || splitArgs[0] != "split" || splitArgs[1] != "right" || splitArgs[len(splitArgs)-2] != "--local" || splitArgs[len(splitArgs)-1] != started.LaunchID {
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
	if _, err := svc.StartLocal(context.Background(), req, t.TempDir(), "", nil); err == nil || err.Error() != "not-in-office" {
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
	socketDir, err := os.MkdirTemp("/tmp", "ao-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	socket, err := net.Listen("unix", filepath.Join(socketDir, "zentty.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	logPath := filepath.Join(t.TempDir(), "agent.log")
	cliLog := filepath.Join(t.TempDir(), "zentty.log")
	agent := filepath.Join(binDir, "claude")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nprintf '%s|%s' \"$AGENT_OFFICE_HIRED\" \"$PWD\" > \"$AGENT_TEST_LOG\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(binDir, "zentty")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nif [ \"$1 $2\" = \"pane rename\" ]; then exit 23; fi\nprintf 'args=%s|pane=%s|token=%s|socket=%s\\n' \"$*\" \"$ZENTTY_PANE_ID\" \"$ZENTTY_PANE_TOKEN\" \"$ZENTTY_INSTANCE_SOCKET\" >> \"$ZENTTY_TEST_LOG\"\n"), 0700); err != nil {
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
	t.Setenv("ZENTTY_INSTANCE_SOCKET", socket.Addr().String())
	const pane = "pn_01234567-89ab-cdef-0123-456789abcdef"
	const wl = "wl_01234567-89ab-cdef-0123-456789abcdef"
	var splitArgs []string
	svc := NewService(home, "/bin/agent-office", 3434, Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Split: func(_ context.Context, _ string, _ []string, args []string) error {
			splitArgs = append([]string(nil), args...)
			if args[len(args)-2] != "--local" {
				return errors.New("local hire-run mode was not selected")
			}
			return RunLocal(home, args[len(args)-1])
		},
	})
	env := []string{"PATH=" + binDir, "ZENTTY_PANE_ID=" + pane, "ZENTTY_PANE_TOKEN=" + strings.Repeat("a", 64), "ZENTTY_WORKLANE_ID=" + wl, "ZENTTY_INSTANCE_SOCKET=" + socket.Addr().String()}
	var hireRunLog strings.Builder
	previousLogWriter := log.Writer()
	log.SetOutput(&hireRunLog)
	defer log.SetOutput(previousLogWriter)
	started, err := svc.StartLocal(context.Background(), Request{Agent: "claude", Model: "default", Effort: "default", Role: "developer", Task: "work", WorklaneID: wl}, cwd, "Worker", env)
	if err != nil {
		t.Fatal(err)
	}
	if started.LaunchID == "" || len(splitArgs) < 3 || splitArgs[len(splitArgs)-2] != "--local" {
		t.Fatalf("CLI hire did not use local runner: launch=%#v args=%q", started, splitArgs)
	}
	if !strings.Contains(hireRunLog.String(), "[hire-run] could not rename pane to \"Worker\": exit status 23") {
		t.Fatalf("rename failure was not logged: %q", hireRunLog.String())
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
	if !strings.Contains(string(renames), "args=pane close") {
		t.Fatalf("rename/close calls %q", renames)
	}
	for _, dir := range []string{filepath.Join(home, "hire"), filepath.Join(home, "hired")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("legacy launch directory %q exists: %v", dir, err)
		}
	}
}

func TestRehireLocalUsesSavedLaunchAndConversation(t *testing.T) {
	home := t.TempDir()
	setupHireTestState(t, home)
	db := hireTestDB(home)
	if db == nil {
		t.Fatal("missing test state DB")
	}
	cwd := t.TempDir()
	sourcePane := "pn_11234567-89ab-cdef-0123-456789abcdef"
	sourceWorklane := "wl_11234567-89ab-cdef-0123-456789abcdef"
	currentWorklane := "wl_21234567-89ab-cdef-0123-456789abcdef"
	sessionID := "codex:01234567-89ab-cdef-0123-456789abcdef"
	launchID := strings.Repeat("b", 32)
	claimedAt := time.Now().UnixMilli()
	readyAt := claimedAt
	if err := db.PutLaunch(statedb.Launch{LaunchID: launchID, Agent: "codex", Model: "gpt-6.3-astra", Effort: "high", RolePrompt: "Keep the exact role", AgentArgsJSON: `["--sandbox","workspace-write"]`, Task: "the old private task", BinPath: "/opt/codex", WorklaneID: sourceWorklane, RequestedBy: sourcePane, CreatedAt: claimedAt, ReadyPaneID: sourcePane, ReadyAt: &readyAt, State: "ready", Origin: "test", ClaimedAt: &claimedAt, CWD: cwd, Title: "Old Worker"}); err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().UnixMilli()
	if err := db.PutHired(statedb.Hired{PaneID: sourcePane, LaunchID: launchID, Agent: "codex", WorklaneID: sourceWorklane, PID: 2, AgentPID: 2, BootTime: 1, CreatedAt: createdAt, Origin: "test", SessionID: sessionID}); err != nil {
		t.Fatal(err)
	}
	socketDir, err := os.MkdirTemp("/tmp", "ao-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	socket, err := net.Listen("unix", filepath.Join(socketDir, "zentty.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	const requester = "pn_21234567-89ab-cdef-0123-456789abcdef"
	var captured statedb.Launch
	var splitArgs []string
	svc := NewService(home, "/bin/agent-office", 3434, Dependencies{
		LookPath: func(string) (string, error) { return "/bin/zentty", nil },
		Split: func(_ context.Context, _ string, _ []string, args []string) error {
			splitArgs = append([]string(nil), args...)
			client, _ := hiredStateClient(home)
			launch, err := client.ClaimLaunch(args[len(args)-1])
			if err != nil {
				return err
			}
			captured = *launch
			return client.ReadyLaunch(launch.LaunchID, "pn_31234567-89ab-cdef-0123-456789abcdef")
		},
	})
	env := []string{"ZENTTY_PANE_ID=" + requester, "ZENTTY_PANE_TOKEN=" + strings.Repeat("a", 64), "ZENTTY_WORKLANE_ID=" + currentWorklane, "ZENTTY_INSTANCE_SOCKET=" + socket.Addr().String(), "ZENTTY_CLI_BIN=/bin/zentty"}
	codexHome := t.TempDir()
	lockDir := filepath.Join(codexHome, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(lockDir, "01234567-89ab-cdef-0123-456789abcdef.lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(codexHome, "ready")
	lockHolder := exec.Command(os.Args[0], "-test.run=^TestCodexLockHolderProcess$")
	lockHolder.Env = append(os.Environ(), "CODEX_TEST_LOCK="+lockPath, "CODEX_TEST_READY="+ready)
	if err := lockHolder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lockHolder.Process.Kill(); _ = lockHolder.Wait() })
	for i := 0; i < 100 && !codexTestFileExists(ready); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !codexTestFileExists(ready) {
		t.Fatal("lock holder did not start")
	}
	lockedEnv := append(append([]string(nil), env...), "CODEX_HOME="+codexHome)
	if _, err := svc.RehireLocal(context.Background(), sourcePane, lockedEnv); err == nil || err.Error() != "session-open-elsewhere" {
		t.Fatalf("locked rehire error=%v, want session-open-elsewhere", err)
	}
	stored, err := db.GetHired(sourcePane)
	if err != nil || stored.EndedAt != nil {
		t.Fatalf("locked rehire changed hired record: hired=%+v err=%v", stored, err)
	}
	_ = lockHolder.Process.Kill()
	_ = lockHolder.Wait()
	started, err := svc.RehireLocal(context.Background(), sourcePane, env)
	if err != nil {
		t.Fatal(err)
	}
	if started.LaunchID == "" || started.WorklaneID != currentWorklane || len(splitArgs) < 3 || splitArgs[len(splitArgs)-2] != "--local" {
		t.Fatalf("rehire result=%+v args=%q", started, splitArgs)
	}
	resolvedCWD, _ := filepath.EvalSymlinks(cwd)
	if captured.Agent != "codex" || captured.Model != "gpt-6.3-astra" || captured.Effort != "high" || captured.RolePrompt != "Keep the exact role" || captured.AgentArgsJSON != `["--sandbox","workspace-write"]` || captured.BinPath != "/opt/codex" || captured.CWD != resolvedCWD || captured.Title != "Old Worker" || captured.ResumeSessionID != sessionID || captured.ResumeLatest || captured.Task != "" {
		t.Fatalf("rehire launch lost saved fields: %+v", captured)
	}
}

func TestRehireLocalRejectsRunningUnknownAndHiredCaller(t *testing.T) {
	home := t.TempDir()
	setupHireTestState(t, home)
	socketDir, err := os.MkdirTemp("/tmp", "ao-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	socket, err := net.Listen("unix", filepath.Join(socketDir, "zentty.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	cli := filepath.Join(socketDir, "zentty")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nprintf '[{\"id\":\"pn_11234567-89ab-cdef-0123-456789abcdef\",\"worklaneID\":\"wl_11234567-89ab-cdef-0123-456789abcdef\"}]'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const paneID = "pn_11234567-89ab-cdef-0123-456789abcdef"
	const worklane = "wl_11234567-89ab-cdef-0123-456789abcdef"
	const current = "wl_21234567-89ab-cdef-0123-456789abcdef"
	const launchID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := hireTestDB(home).PutLaunch(statedb.Launch{LaunchID: launchID, Agent: "claude", Model: "default", RolePrompt: "role", WorklaneID: worklane, RequestedBy: paneID, CreatedAt: time.Now().UnixMilli(), State: "ready", Origin: "test", CWD: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if err := hireTestDB(home).PutHired(statedb.Hired{PaneID: paneID, LaunchID: launchID, Agent: "claude", WorklaneID: worklane, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot.Unix(), CreatedAt: time.Now().UnixMilli(), Origin: "test", SessionID: "claude:01234567-89ab-cdef-0123-456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	svc := NewService(home, "/bin/agent-office", 3434, Dependencies{LookPath: func(string) (string, error) { return cli, nil }, Split: func(context.Context, string, []string, []string) error { return nil }})
	env := []string{"ZENTTY_PANE_ID=pn_21234567-89ab-cdef-0123-456789abcdef", "ZENTTY_PANE_TOKEN=" + strings.Repeat("a", 64), "ZENTTY_WORKLANE_ID=" + current, "ZENTTY_INSTANCE_SOCKET=" + socket.Addr().String(), "ZENTTY_CLI_BIN=" + cli}
	if _, err := svc.RehireLocal(context.Background(), paneID, env); err == nil || err.Error() != "already-running" {
		t.Fatalf("running pane error=%v", err)
	}
	if _, err := svc.RehireLocal(context.Background(), "pn_99999999-9999-9999-9999-999999999999", env); err == nil || err.Error() != "unknown-pane" {
		t.Fatalf("unknown pane error=%v", err)
	}
	env = append(env, "AGENT_OFFICE_HIRED=1")
	if _, err := svc.RehireLocal(context.Background(), paneID, env); err == nil || err.Error() != "hired-cannot-hire" {
		t.Fatalf("hired caller error=%v", err)
	}
}

func TestRehireLocalKeepsLiveHireWithoutSession(t *testing.T) {
	home := t.TempDir()
	setupHireTestState(t, home)
	db := hireTestDB(home)
	if db == nil {
		t.Fatal("missing test state DB")
	}
	socketDir, err := os.MkdirTemp("/tmp", "ao-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	socket, err := net.Listen("unix", filepath.Join(socketDir, "zentty.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	const paneID = "pn_11234567-89ab-cdef-0123-456789abcdef"
	const worklane = "wl_11234567-89ab-cdef-0123-456789abcdef"
	launchID := strings.Repeat("d", 32)
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutLaunch(statedb.Launch{LaunchID: launchID, Agent: "claude", Model: "default", WorklaneID: worklane, CreatedAt: time.Now().UnixMilli(), State: "ready", Origin: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutHired(statedb.Hired{PaneID: paneID, LaunchID: launchID, Agent: "claude", WorklaneID: worklane, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot.Unix(), CreatedAt: time.Now().UnixMilli(), Origin: "test"}); err != nil {
		t.Fatal(err)
	}
	splitCalled := false
	svc := NewService(home, "/bin/agent-office", 3434, Dependencies{
		LookPath: func(string) (string, error) { return "/bin/zentty", nil },
		Split: func(context.Context, string, []string, []string) error {
			splitCalled = true
			return nil
		},
	})
	env := []string{"ZENTTY_PANE_ID=pn_21234567-89ab-cdef-0123-456789abcdef", "ZENTTY_PANE_TOKEN=" + strings.Repeat("a", 64), "ZENTTY_WORKLANE_ID=wl_21234567-89ab-cdef-0123-456789abcdef", "ZENTTY_INSTANCE_SOCKET=" + socket.Addr().String(), "ZENTTY_CLI_BIN=/bin/zentty"}
	if _, err := svc.RehireLocal(context.Background(), paneID, env); err == nil || err.Error() != "already-running" {
		t.Fatalf("live pane without a session error=%v, want already-running", err)
	}
	stored, err := db.GetHiredForOrigin("test", paneID)
	if err != nil || stored.EndedAt != nil {
		t.Fatalf("live hired record changed: record=%+v err=%v", stored, err)
	}
	if splitCalled {
		t.Fatal("rehire split a new pane while source agent was alive")
	}
}
