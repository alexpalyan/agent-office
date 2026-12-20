package hire

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	go func() { done <- runTrackedAgent(home, "claude", testHiredWL, testHiredPane, agent, nil, os.Environ()) }()
	path := filepath.Join(hiredRecordsDir(home), testHiredPane+".json")
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var record hiredPaneRecord
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}
			if record.Agent != "claude" || record.WorklaneID != testHiredWL || record.PID != os.Getpid() || record.AgentPID <= 1 || record.AgentPID == record.PID || record.BootTime.IsZero() || record.CreatedAt.IsZero() {
				t.Fatalf("hired pane record = %#v", record)
			}
			if !strings.Contains(string(data), `"transcriptPath":""`) {
				t.Fatalf("initial hired record has no empty transcriptPath field: %s", data)
			}
			fileInfo, err := os.Stat(path)
			if err != nil || fileInfo.Mode().Perm() != 0o600 {
				t.Fatalf("record mode/stat = %v, %v", fileInfo, err)
			}
			dirInfo, err := os.Stat(hiredRecordsDir(home))
			if err != nil || dirInfo.Mode().Perm() != 0o700 {
				t.Fatalf("record directory mode/stat = %v, %v", dirInfo, err)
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
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("record remains after agent exit: %v", err)
	}
	t.Setenv("AGENT_STATUS", "7")
	if err := runTrackedAgent(home, "claude", testHiredWL, testHiredPane, agent, nil, os.Environ()); err == nil {
		t.Fatal("nonzero agent exit returned success")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("record remains after nonzero agent exit: %v", err)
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
	if err := runTrackedAgentWithBootTime(bootFailureHome, "claude", testHiredWL, testHiredPane, agent, nil, os.Environ(), bootFailure); err != nil {
		t.Fatalf("agent failed after boot-time lookup error: %v", err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "ran" {
		t.Fatalf("agent did not run after boot-time error: %q, %v", data, err)
	}

	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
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
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := runTrackedAgentWithBootTime(writeFailureHome, "claude", testHiredWL, testHiredPane, agent, nil, os.Environ(), func() (time.Time, error) { return boot, nil }); err != nil {
		t.Fatalf("agent failed after record-write error: %v", err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "ran" {
		t.Fatalf("agent did not run after record-write error: %q, %v", data, err)
	}
	if info, err := os.Lstat(hiredRecordsDir(writeFailureHome)); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("record write failure removed/changed the symlink: %v, %v", info, err)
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
		{name: "pane missing", record: hiredPaneRecord{Agent: "gemini", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: now}, listOutput: `[]`, wantRemove: true},
		{name: "older than seven days", record: hiredPaneRecord{Agent: "gemini", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: now.Add(-hiredRecordTTL - time.Second)}, listOutput: `[]`, wantRemove: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := ensurePrivateDir(hiredRecordsDir(home)); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(hiredRecordsDir(home), testHiredPane+".json")
			data, err := json.Marshal(tc.record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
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
			_, statErr := os.Lstat(path)
			gotRemoved := os.IsNotExist(statErr)
			if gotRemoved != tc.wantRemove {
				t.Fatalf("record removed=%t, want %t (stat error %v)", gotRemoved, tc.wantRemove, statErr)
			}
		})
	}
}

func TestHiredRecordSymlinkIsRemovedWithoutReadingTarget(t *testing.T) {
	home := t.TempDir()
	dir := hiredRecordsDir(home)
	if err := ensurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(target, []byte(`{"agent":"claude"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, testHiredPane+".json")
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if records, err := loadValidHiredRecords(home, "", "", time.Now().UTC()); err != nil || len(records) != 0 {
		t.Fatalf("symlink yielded records=%#v err=%v", records, err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("record symlink remains: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("symlink target was changed: %v", err)
	}
}

func TestReadTargetUsesValidHiredRecordWhenZenttyOmitsAgentTool(t *testing.T) {
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, testHiredPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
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

func TestSetHiredPaneLastAnswerPersistsCodexTimestamp(t *testing.T) {
	home := t.TempDir()
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneRecord(home, testHiredPane, hiredPaneRecord{Agent: "codex", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	listing := fmt.Sprintf(`[{"id":%q,"worklaneID":%q}]`, testHiredPane, testHiredWL)
	cli := writeHiredListCLI(t, listing)
	at := time.Now().UTC()
	if !setHiredPaneLastAnswer(home, cli, "/tmp/hired-records-test.sock", testHiredPane, testHiredWL, os.Getpid(), at) {
		t.Fatal("failed to store Codex answer timestamp")
	}
	raw, err := os.ReadFile(filepath.Join(hiredRecordsDir(home), testHiredPane+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record hiredPaneRecord
	if err = json.Unmarshal(raw, &record); err != nil || !record.LastAnswerAt.Equal(at.Truncate(time.Second)) {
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
	if err := writeHiredPaneRecord(home, testHiredPane, hiredPaneRecord{Agent: "claude", WorklaneID: testHiredWL, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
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
		if err := writeHiredPaneRecord(home, pane.id, hiredPaneRecord{
			Agent: pane.agent, WorklaneID: pane.wl, PID: os.Getpid(), AgentPID: os.Getpid(),
			BootTime: boot, CreatedAt: time.Now().UTC(),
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
		if agent.PaneID != wantIDs[i] || agent.Agent != panes[i].agent || agent.Title != panes[i].title || agent.State != "idle" || agent.StartedAt.IsZero() {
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
	if err := writeHiredPaneRecord(home, deadPane, hiredPaneRecord{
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
	if _, err := os.Stat(filepath.Join(hiredRecordsDir(home), deadPane+".json")); !os.IsNotExist(err) {
		t.Fatalf("dead agent record stat err=%v, want removed by cleanup", err)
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
