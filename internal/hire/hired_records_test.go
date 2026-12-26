package hire

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testHiredPane = "pn_01234567-89ab-cdef-0123-456789abcdef"
	testHiredWL   = "wl_01234567-89ab-cdef-0123-456789abcdef"
)

func TestHiredPaneRecordLifecycleAndPrivateStorage(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	home := t.TempDir()
	setupHireTestState(t, home)
	if _, err := os.Stat(hiredRecordsDir(home)); !os.IsNotExist(err) {
		t.Fatalf("hired directory exists before run: %v", err)
	}
	bin := t.TempDir()
	agent := filepath.Join(bin, "agent")
	cli := filepath.Join(bin, "zentty")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nsleep 0.2\nexit \"${AGENT_STATUS:-0}\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZENTTY_CLI_BIN", cli)
	t.Setenv("ZENTTY_PANE_ID", testHiredPane)
	t.Setenv("ZENTTY_PANE_TOKEN", strings.Repeat("a", 64))
	t.Setenv("ZENTTY_WORKLANE_ID", testHiredWL)
	t.Setenv("ZENTTY_INSTANCE_SOCKET", filepath.Join(t.TempDir(), "zentty.sock"))
	t.Setenv("AGENT_STATUS", "0")

	done := make(chan error, 1)
	go func() {
		done <- runTrackedAgent(home, "claude", testHiredWL, testHiredPane, agent, nil, os.Environ(), "", nil)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		client, _ := hiredStateClient(home)
		stored, err := client.GetHired(testHiredPane)
		if err == nil {
			record := hiredFromState(stored)
			if record.Agent != "claude" || record.WorklaneID != testHiredWL || record.PID != os.Getpid() || record.AgentPID <= 1 || record.AgentPID == record.PID || record.BootTime.IsZero() || record.CreatedAt.IsZero() {
				t.Fatalf("hired pane record = %#v", record)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("runner did not write record: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	client, _ := hiredStateClient(home)
	if _, err := client.GetHired(testHiredPane); err == nil {
		t.Fatal("record remains in server after agent exit")
	}
	for _, dir := range []string{filepath.Join(home, "hired"), filepath.Join(home, "hire")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("legacy state directory %q exists: %v", dir, err)
		}
	}
	t.Setenv("AGENT_STATUS", "7")
	if err := runTrackedAgent(home, "claude", testHiredWL, testHiredPane, agent, nil, os.Environ(), "", nil); err == nil {
		t.Fatal("nonzero agent exit returned success")
	}
	if _, err := client.GetHired(testHiredPane); err == nil {
		t.Fatal("record remains in server after nonzero agent exit")
	}
}

func TestTrackedAgentContinuesWhenBootTimeOrRecordWriteFails(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(bin, "agent")
	cli := filepath.Join(bin, "zentty")
	marker := filepath.Join(dir, "agent-ran")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nprintf ran > \"$AGENT_MARKER\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZENTTY_CLI_BIN", cli)
	t.Setenv("ZENTTY_PANE_ID", testHiredPane)
	t.Setenv("ZENTTY_PANE_TOKEN", strings.Repeat("a", 64))
	t.Setenv("ZENTTY_WORKLANE_ID", testHiredWL)
	t.Setenv("ZENTTY_INSTANCE_SOCKET", filepath.Join(dir, "zentty.sock"))
	t.Setenv("AGENT_MARKER", marker)

	bootFailureHome := filepath.Join(dir, "boot-failure-home")
	bootFailure := func() (time.Time, error) { return time.Time{}, fmt.Errorf("unavailable") }
	if err := runTrackedAgentWithBootTime(bootFailureHome, "claude", testHiredWL, testHiredPane, agent, nil, os.Environ(), bootFailure, "", nil); err == nil {
		t.Fatal("agent started without a boot time for its hired record")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("agent started after boot-time lookup error: %v", err)
	}

	_ = os.Remove(marker)
	writeFailureHome := filepath.Join(dir, "write-failure-home")
	if err := os.MkdirAll(writeFailureHome, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "outside-hired")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, hiredRecordsDir(writeFailureHome)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	boot := time.Unix(1, 0).UTC()
	if err := runTrackedAgentWithBootTime(writeFailureHome, "claude", testHiredWL, testHiredPane, agent, nil, os.Environ(), func() (time.Time, error) { return boot, nil }, "", nil); err == nil || !strings.Contains(err.Error(), "server-unavailable") {
		t.Fatalf("missing server result = %v, want server-unavailable", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("agent started without a writable server record: %v", err)
	}
}

func TestLoadValidHiredRecordsRequiresLiveSameBootPaneAndRecentRecord(t *testing.T) {
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tests := []struct {
		name       string
		record     hiredPaneRecord
		listOutput string
		wantValid  bool
		wantRemove bool
	}{
		{name: "valid", record: hiredPaneRecord{Agent: "gemini", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: now}, listOutput: `[ {"id":"` + testHiredPane + `","worklaneID":"` + testHiredWL + `"} ]`, wantValid: true},
		{name: "different boot", record: hiredPaneRecord{Agent: "gemini", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot.Add(-time.Second), CreatedAt: now}, wantRemove: true},
		{name: "dead pid", record: hiredPaneRecord{Agent: "gemini", WorklaneID: testHiredWL, PID: 1 << 30, AgentPID: os.Getpid(), BootTime: boot, CreatedAt: now}, wantRemove: true},
		{name: "pane missing but wrapper alive", record: hiredPaneRecord{Agent: "gemini", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: now}, listOutput: `[]`, wantValid: true},
		{name: "older than seven days", record: hiredPaneRecord{Agent: "gemini", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: now.Add(-hiredRecordTTL - time.Second)}, listOutput: `[]`, wantRemove: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := writeHiredPaneForTest(t, home, testHiredPane, tc.record); err != nil {
				t.Fatal(err)
			}
			cli := writeHiredListCLI(t, tc.listOutput)
			valid, err := loadValidHiredRecords(home, cli, "/tmp/hired-records-test.sock", now)
			if err != nil {
				t.Fatal(err)
			}
			_, gotValid := valid[testHiredPane]
			if gotValid != tc.wantValid {
				t.Fatalf("valid record=%t, want %t", gotValid, tc.wantValid)
			}
			_, stateErr := hiredStateClient(home)
			client, _ := hiredStateClient(home)
			_, getErr := client.GetHired(testHiredPane)
			_ = stateErr
			gotRemoved := getErr != nil
			if gotRemoved != tc.wantRemove {
				t.Fatalf("record removed=%t, want %t (state error %v)", gotRemoved, tc.wantRemove, getErr)
			}
		})
	}
}

func TestHiredStateUnavailableWithoutServer(t *testing.T) {
	home := t.TempDir()
	if _, err := loadValidHiredRecords(home, "", "", time.Now().UTC()); err == nil || !strings.Contains(err.Error(), "server-unavailable") {
		t.Fatalf("missing server error = %v", err)
	}
}

func TestReadTargetUsesValidHiredRecordWhenZenttyOmitsAgentTool(t *testing.T) {
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	cliDir := t.TempDir()
	cli := filepath.Join(cliDir, "zentty")
	row := fmt.Sprintf(`[{"id":%q,"worklaneID":%q,"controlToken":%q,"agentStatus":"idle"}]`, testHiredPane, testHiredWL, strings.Repeat("a", 64))
	global := fmt.Sprintf(`[{"id":%q,"worklaneID":%q}]`, testHiredPane, testHiredWL)
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n  'list --include-control-token') printf '%%s\\n' %q ;;\n  'list --json') printf '%%s\\n' %q ;;\n  *) exit 0 ;;\nesac\n", row, global)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	target, err := readTargetWithHired(context.Background(), cli, "/tmp/hired-records-test.sock", testHiredWL, testHiredPane, home)
	if err != nil || target.Agent != "claude" {
		t.Fatalf("target=%#v err=%v, want agent from valid record", target, err)
	}
}

func TestReadValidHiredRecordIgnoresMissingPaneListing(t *testing.T) {
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	cli := writeHiredListCLI(t, `[]`)
	record, ok := readValidHiredRecord(home, cli, "/tmp/hired-records-test.sock", testHiredPane, testHiredWL)
	if !ok || record.Agent != "claude" {
		t.Fatalf("record=%#v ok=%t, want live record", record, ok)
	}
	client, _ := hiredStateClient(home)
	if _, err := client.GetHired(testHiredPane); err != nil {
		t.Fatalf("record was deleted: %v", err)
	}
}

func TestSetHiredPaneLastAnswerPersistsCodexTimestamp(t *testing.T) {
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{Agent: "codex", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	listing := fmt.Sprintf(`[{"id":%q,"worklaneID":%q}]`, testHiredPane, testHiredWL)
	cli := writeHiredListCLI(t, listing)
	at := time.Now().UTC()
	if !setHiredPaneLastAnswer(home, cli, "/tmp/hired-records-test.sock", testHiredPane, testHiredWL, os.Getpid(), at) {
		t.Fatal("failed to store Codex answer timestamp")
	}
	record := readHiredPaneForTest(t, home, testHiredPane)
	if record.LastAnswerAt.UnixMilli() != at.UnixMilli() {
		t.Fatalf("record LastAnswerAt=%s err=%v", record.LastAnswerAt, err)
	}
}

func TestWaitAndAnswerCanUseValidHiredRecordWhenAgentToolIsMissing(t *testing.T) {
	t.Setenv("AGENT_OFFICE_HIRED", "")
	t.Setenv("ZENTTY_PANE_ID", "")
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	cli := writeAgentlessTargetCLI(t, "idle")
	var got WaitResult
	err = RunWait(context.Background(), cli, "/tmp/hired-records-test.sock", testHiredWL, testHiredPane, 40, time.Second, func(result WaitResult) error {
		got = result
		return nil
	}, home)
	if err != nil || got.Event != "idle" || got.Agent != "claude" {
		t.Fatalf("wait result=%#v err=%v", got, err)
	}
	_, err = RunAnswer(context.Background(), cli, "/tmp/hired-records-test.sock", testHiredWL, testHiredPane, "", "", 1, "", true, false, home)
	if err == nil || err.Error() != "prompt-changed" {
		t.Fatalf("answer err=%v, want prompt-changed after resolving agent from hired record", err)
	}
}

func TestListHiredAgentsScopesWorklaneAndOmitsOwnPane(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	otherWL := "wl_aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	panes := []struct {
		id, wl, agent, title string
	}{
		{testHiredPane, testHiredWL, "claude", "Claude task"},
		{"pn_11111111-1111-1111-1111-111111111111", testHiredWL, "codex", "Codex task"},
		{"pn_22222222-2222-2222-2222-222222222222", otherWL, "gemini", "Other lane"},
		{"pn_33333333-3333-3333-3333-333333333333", testHiredWL, "claude", "My pane"},
	}
	rows := make([]string, 0, len(panes))
	for _, pane := range panes {
		rows = append(rows, fmt.Sprintf(`{"id":%q,"worklaneID":%q,"controlToken":%q,"agentTool":%q,"agentStatus":"idle","title":%q}`, pane.id, pane.wl, strings.Repeat("a", 64), pane.agent, pane.title))
		if err := writeHiredPaneForTest(t, home, pane.id, hiredPaneRecord{
			Agent: pane.agent, WorklaneID: pane.wl, PID: os.Getpid(), AgentPID: os.Getpid(),
			BootTime: boot, CreatedAt: time.Now().UTC(), ResumeFailed: pane.id == panes[0].id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	jsonRows := "[" + strings.Join(rows, ",") + "]"
	cli := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n  \"list --include-control-token\") printf '%%s' %q ;;\n  \"list --json\") printf '%%s' %q ;;\n  \"pane read\") printf 'plain\\n' ;;\n  *) exit 0 ;;\nesac\n", jsonRows, jsonRows)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := ListHiredAgents(context.Background(), home, cli, "/tmp/zentty.sock", testHiredWL, panes[3].id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("listed agents = %#v, want two current-lane agents", got)
	}
	wantIDs := []string{panes[0].id, panes[1].id}
	for i, agent := range got {
		if agent.PaneID != wantIDs[i] || agent.Agent != panes[i].agent || agent.Title != panes[i].title || agent.State != "idle" || agent.StartedAt.IsZero() || agent.ResumeFailed != (i == 0) {
			t.Fatalf("listed agent[%d] = %#v", i, agent)
		}
	}
	if _, err := ListHiredAgents(context.Background(), home, cli, "/tmp/zentty.sock", "", ""); err == nil || err.Error() != "no-worklane" {
		t.Fatalf("missing Worklane err=%v, want no-worklane", err)
	}
}

func TestListHiredAgentsCleanupRemovesDeadAgentRecord(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	deadPane := "pn_44444444-4444-4444-4444-444444444444"
	if err := writeHiredPaneForTest(t, home, deadPane, hiredPaneRecord{
		Agent: "claude", WorklaneID: testHiredWL, PID: 99999999, AgentPID: 99999999,
		BootTime: boot, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "zentty")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nprintf '[]\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := ListHiredAgents(context.Background(), home, cli, "/tmp/zentty.sock", testHiredWL, "")
	if err != nil || len(got) != 0 {
		t.Fatalf("listed agents=%#v err=%v, want empty after stale cleanup", got, err)
	}
	client, _ := hiredStateClient(home)
	if _, err := client.GetHired(deadPane); err == nil {
		t.Fatal("dead agent record remains in server after cleanup")
	}
	log, err := os.ReadFile(filepath.Join(home, "logs", "control.log"))
	if err != nil || !strings.Contains(string(log), `"reason":"wrapper-dead"`) || !strings.Contains(string(log), deadPane) {
		t.Fatalf("dead record close was not logged: %s (err %v)", log, err)
	}
}

func TestHiredRecordCleanupLogsCallingOperation(t *testing.T) {
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	deadPID := 1 << 30
	newHomeWithDeadRecord := func(t *testing.T) string {
		t.Helper()
		home := t.TempDir()
		if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: deadPID, AgentPID: deadPID, BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		return home
	}

	hiredHome := newHomeWithDeadRecord(t)
	if _, err := ListHiredAgents(context.Background(), hiredHome, writeHiredListCLI(t, `[]`), "/tmp/hired-records-test.sock", testHiredWL, ""); err != nil {
		t.Fatal(err)
	}
	hiredLog, err := os.ReadFile(filepath.Join(hiredHome, "logs", "control.log"))
	if err != nil || !strings.Contains(string(hiredLog), `"proc":"cli","op":"hired"`) || !strings.Contains(string(hiredLog), `"result":"hired-closed"`) {
		t.Fatalf("hired close log=%s err=%v", hiredLog, err)
	}

	waitHome := newHomeWithDeadRecord(t)
	cli := fakePaneResolutionCLI(t, `[]`, `[]`)
	_ = RunWait(context.Background(), cli, "/tmp/hired-records-test.sock", testHiredWL, testHiredPane, 40, time.Second, func(WaitResult) error { return nil }, waitHome)
	waitLog, err := os.ReadFile(filepath.Join(waitHome, "logs", "control.log"))
	if err != nil || !strings.Contains(string(waitLog), `"proc":"cli","op":"wait"`) || !strings.Contains(string(waitLog), `"result":"hired-closed"`) {
		t.Fatalf("wait close log=%s err=%v", waitLog, err)
	}
}

func TestWrapperPIDStartTimeMustPrecedeRecord(t *testing.T) {
	createdAt := time.UnixMilli(1_800_000_000_000)
	if !wrapperStartTimeMatches(createdAt, createdAt.UnixMilli(), true) || !wrapperStartTimeMatches(createdAt, 0, false) {
		t.Fatal("matching or unavailable process start time should remain acceptable")
	}
	if wrapperStartTimeMatches(createdAt, createdAt.UnixMilli()+1, true) {
		t.Fatal("a process started after record creation must be treated as PID reuse")
	}
}

func TestListHiredAgentsKeepsLiveRecordUnknownWhenPaneListingFails(t *testing.T) {
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, testHiredPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "zentty")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := ListHiredAgents(context.Background(), home, cli, "/tmp/zentty.sock", testHiredWL, "")
	if err != nil || len(got) != 1 || got[0].PaneID != testHiredPane || got[0].State != "unknown" {
		t.Fatalf("listed agents=%#v err=%v, want live unknown agent", got, err)
	}
}

func TestListHiredAgentsIncludesOpenCodexQuestions(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	paneID := "pn_55555555-5555-5555-5555-555555555555"
	session := "test-hired-question"
	rolloutDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "25")
	if err := os.MkdirAll(rolloutDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeCodexQuestionRollout(t, filepath.Join(rolloutDir, "rollout-"+session+".jsonl"))
	if err := writeHiredPaneForTest(t, home, paneID, hiredPaneRecord{Agent: "codex", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC(), SessionID: "codex:" + session}); err != nil {
		t.Fatal(err)
	}
	row := fmt.Sprintf(`{"id":%q,"worklaneID":%q,"controlToken":%q,"agentTool":"Codex","agentStatus":"running","sessionId":%q,"title":"Question agent"}`, paneID, testHiredWL, strings.Repeat("a", 64), "codex:"+session)
	global := fmt.Sprintf(`[{"id":%q,"worklaneID":%q}]`, paneID, testHiredWL)
	cli := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n  'list --include-control-token') printf '[%%s]\\n' %q ;;\n  'list --json') printf '%%s\\n' %q ;;\n  'pane read') cat %q ;;\n  *) exit 0 ;;\nesac\n", row, global, filepath.Join("..", "control", "testdata", "codex-running.txt"))
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := ListHiredAgents(context.Background(), home, cli, "/tmp/zentty.sock", testHiredWL, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].State != "running" || len(got[0].Questions) != 1 || got[0].Questions[0].Title != "Pick a fruit" || !reflect.DeepEqual(got[0].Questions[0].Options, []string{"Apple", "Banana", "Cherry", "Other"}) {
		t.Fatalf("hired agents = %#v", got)
	}
}

func TestListHiredAgentsShowsCodexFolderTrustAsWaiting(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	paneID := "pn_66666666-6666-6666-6666-666666666666"
	if err := writeHiredPaneForTest(t, home, paneID, hiredPaneRecord{
		Agent: "codex", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(),
		BootTime: boot, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join("testdata", "codex-folder-access.txt")
	row := fmt.Sprintf(`{"id":%q,"worklaneID":%q,"controlToken":%q,"agentTool":"Codex","agentStatus":"needs-input","title":"Trust agent"}`, paneID, testHiredWL, strings.Repeat("a", 64))
	global := fmt.Sprintf(`[{"id":%q,"worklaneID":%q}]`, paneID, testHiredWL)
	cli := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n  'list --include-control-token') printf '[%%s]\\n' %q ;;\n  'list --json') printf '%%s\\n' %q ;;\n  'pane read') cat %q ;;\n  *) exit 0 ;;\nesac\n", row, global, fixture)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := ListHiredAgents(context.Background(), home, cli, "/tmp/zentty.sock", testHiredWL, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].State != "needs-input" {
		t.Fatalf("hired agents = %#v, want Codex folder trust state needs-input", got)
	}
}

func writeAgentlessTargetCLI(t *testing.T, status string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zentty")
	row := fmt.Sprintf(`[{"id":%q,"worklaneID":%q,"controlToken":%q,"agentStatus":%q}]`, testHiredPane, testHiredWL, strings.Repeat("a", 64), status)
	global := fmt.Sprintf(`[{"id":%q,"worklaneID":%q}]`, testHiredPane, testHiredWL)
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n  'list --include-control-token') printf '%%s\\n' %q ;;\n  'list --json') printf '%%s\\n' %q ;;\n  'pane read') printf 'ordinary screen' ;;\n  *) exit 0 ;;\nesac\n", row, global)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeHiredListCLI(t *testing.T, output string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zentty")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' %q\n", output)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
