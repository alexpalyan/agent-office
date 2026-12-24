package zentty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPaneSourceSuppliesDataAndLookupErrors(t *testing.T) {
	defer SetPaneSource(nil)
	record := testRecord("source-session", testPane1, "/tmp/zentty.sock", "/usr/bin/zentty")
	lookupFailure := errors.New("server-unavailable")
	var put, deleted bool
	SetPaneSource(&PaneSource{
		Get: func(session string) (PaneRecord, bool, error) {
			if session == "missing" {
				return PaneRecord{}, false, lookupFailure
			}
			return record, true, nil
		},
		List:   func() ([]PaneRecord, error) { return []PaneRecord{record}, nil },
		Put:    func(p PaneRecord) error { put = p.SessionID == record.SessionID; return nil },
		Delete: func(session string) error { deleted = session == record.SessionID; return nil },
	})
	got, ok, err := LookupPaneRecord(t.TempDir(), record.SessionID)
	if err != nil || !ok || got.Token != record.Token {
		t.Fatalf("lookup=%+v ok=%v err=%v", got, ok, err)
	}
	if _, ok, err = LookupPaneRecord(t.TempDir(), "missing"); ok || !errors.Is(err, lookupFailure) {
		t.Fatalf("missing lookup ok=%v err=%v", ok, err)
	}
	if rows := ReadPaneRecords(filepath.Join(t.TempDir(), DirName)); len(rows) != 1 || rows[0].SessionID != record.SessionID {
		t.Fatalf("records=%+v", rows)
	}
	if err := WritePane(t.TempDir(), record); err != nil || !put {
		t.Fatalf("write called source=%v err=%v", put, err)
	}
	if err := RemovePane(t.TempDir(), record.SessionID); err != nil || !deleted {
		t.Fatalf("delete called source=%v err=%v", deleted, err)
	}
}

const (
	testPane1 = "pn_12345678-1234-1234-1234-123456789abc"
	testPane2 = "pn_12345678-1234-1234-1234-123456789abd"
	testToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestSessionFileNameRejectsUnsafeIDsAndEscapesSeparators(t *testing.T) {
	name, err := SessionFileName("codex:thread_1")
	if err != nil || name != "codex_cthread__1.json" {
		t.Fatalf("name=%q err=%v", name, err)
	}
	for _, id := range []string{"", "../escape", "a..b", "claude/a", `claude\\a`, ".hidden"} {
		if _, err := SessionFileName(id); err == nil {
			t.Errorf("SessionFileName(%q) unexpectedly accepted", id)
		}
	}
}

func TestWritePaneIsPrivateAndDoesNotRewriteUnchangedRecord(t *testing.T) {
	home := t.TempDir()
	record := testRecord("codex:thread_1", testPane1, filepath.Join(home, "ipc", "zentty.sock"), filepath.Join(home, "zentty"))
	if err := WritePane(home, record); err != nil {
		t.Fatal(err)
	}
	name, _ := SessionFileName(record.SessionID)
	path := filepath.Join(home, DirName, name)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("permissions: file=%o dir=%o", info.Mode().Perm(), dirInfo.Mode().Perm())
	}
	before := info.ModTime()
	time.Sleep(15 * time.Millisecond)
	if err := WritePane(home, record); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(before) {
		t.Fatalf("unchanged pane record was rewritten: %s -> %s", before, info.ModTime())
	}
}

func TestRecordFromEnvValidatesRequiredMetadata(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ZENTTY_PANE_ID", testPane1)
	t.Setenv("ZENTTY_PANE_TOKEN", testToken)
	t.Setenv("ZENTTY_INSTANCE_SOCKET", filepath.Join(home, "ipc", "zentty.sock"))
	t.Setenv("ZENTTY_CLI_BIN", filepath.Join(home, "zentty"))
	t.Setenv("ZENTTY_WORKLANE_ID", "wl_12345678-1234-1234-1234-123456789abc")
	if err := RecordFromEnv(home, "claude-session", "claude"); err != nil {
		t.Fatal(err)
	}
	name, _ := SessionFileName("claude-session")
	path := filepath.Join(home, DirName, name)
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	stored, err := readPane(path)
	if err != nil || stored.WorklaneID != "wl_12345678-1234-1234-1234-123456789abc" {
		t.Fatalf("stored worklane ID=%q err=%v", stored.WorklaneID, err)
	}

	for _, tc := range []struct {
		name, value string
	}{
		{"ZENTTY_PANE_ID", "bad-pane"},
		{"ZENTTY_PANE_TOKEN", "short"},
		{"ZENTTY_INSTANCE_SOCKET", "/tmp/../zentty.sock"},
		{"ZENTTY_CLI_BIN", "relative/zentty"},
		{"ZENTTY_WORKLANE_ID", "worklane-invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badHome := t.TempDir()
			t.Setenv(tc.name, tc.value)
			if err := RecordFromEnv(badHome, "claude-session", "claude"); err == nil {
				t.Fatal("expected invalid environment to be rejected")
			}
			if _, err := os.Stat(filepath.Join(badHome, DirName)); !os.IsNotExist(err) {
				t.Fatalf("invalid metadata wrote a pane record: %v", err)
			}
		})
	}
	missingHome := t.TempDir()
	t.Setenv("ZENTTY_PANE_TOKEN", "")
	if err := RecordFromEnv(missingHome, "claude-session", "claude"); err == nil {
		t.Fatal("missing required pane token was accepted")
	}
	if _, err := os.Stat(filepath.Join(missingHome, DirName)); !os.IsNotExist(err) {
		t.Fatalf("missing token wrote a pane record: %v", err)
	}
}

func TestWritePaneRejectsSymlinkedDirectoryAndFile(t *testing.T) {
	home := t.TempDir()
	record := testRecord("claude-session", testPane1, filepath.Join(home, "ipc", "zentty.sock"), "")
	outside := filepath.Join(home, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, DirName)); err != nil {
		t.Fatal(err)
	}
	if err := WritePane(home, record); err == nil {
		t.Fatal("symlinked panes directory was accepted")
	}
	if err := os.Remove(filepath.Join(home, DirName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, DirName), 0o700); err != nil {
		t.Fatal(err)
	}
	name, _ := SessionFileName(record.SessionID)
	link := filepath.Join(home, DirName, name)
	if err := os.Symlink(filepath.Join(outside, "sentinel"), link); err != nil {
		t.Fatal(err)
	}
	if err := WritePane(home, record); err == nil {
		t.Fatal("symlinked pane file was accepted")
	}
}

func TestLivePanesGroupsSocketAndCleansOldMissingPane(t *testing.T) {
	home := t.TempDir()
	panesDir := filepath.Join(home, DirName)
	if err := os.Mkdir(panesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(home, "ipc", "zentty.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(home, "zentty")
	callLog := filepath.Join(home, "calls")
	t.Setenv("ZENTTY_PANE_TOKEN", testToken)
	t.Setenv("ZENTTY_PANE_ID", testPane2)
	script := fmt.Sprintf("#!/bin/sh\nprintf 'token=%%s pane=%%s socket=%%s\\n' \"${ZENTTY_PANE_TOKEN-unset}\" \"${ZENTTY_PANE_ID-unset}\" \"$ZENTTY_INSTANCE_SOCKET\" >> %q\nprintf '%%s\\n' '[{\"id\":%q}]'\n", callLog, testPane1)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestPane(t, panesDir, testRecord("claude-session", testPane1, socket, cli))
	old := testRecord("codex:old-thread", testPane2, socket, cli)
	old.UpdatedAt = time.Now().Add(-25 * time.Hour)
	writeTestPane(t, panesDir, old)

	live := LivePanes(context.Background(), panesDir)
	if len(live) != 1 || live["claude-session"] != testPane1 {
		t.Fatalf("live panes=%v", live)
	}
	if _, err := os.Stat(filepath.Join(panesDir, mustSessionFileName(t, old.SessionID))); !os.IsNotExist(err) {
		t.Fatalf("old missing pane record was not cleaned up: %v", err)
	}
	calls, err := os.ReadFile(callLog)
	if err != nil || strings.TrimSpace(string(calls)) != "token=unset pane=unset socket="+socket {
		t.Fatalf("socket probe calls=%q err=%v, want one call", calls, err)
	}
}

func TestLivePanesCleansStaleRecordWhenSocketIsMissing(t *testing.T) {
	home := t.TempDir()
	panesDir := filepath.Join(home, DirName)
	if err := os.Mkdir(panesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	callLog := filepath.Join(home, "calls")
	cli := filepath.Join(home, "zentty")
	if err := os.WriteFile(cli, []byte(fmt.Sprintf("#!/bin/sh\nprintf called >> %q\n", callLog)), 0o700); err != nil {
		t.Fatal(err)
	}
	old := testRecord("antigravity:old-session", testPane1, filepath.Join(home, "gone", "zentty.sock"), cli)
	old.UpdatedAt = time.Now().Add(-25 * time.Hour)
	writeTestPane(t, panesDir, old)
	if got := LivePanes(context.Background(), panesDir); len(got) != 0 {
		t.Fatalf("missing socket returned sessions: %v", got)
	}
	if _, err := os.Stat(filepath.Join(panesDir, mustSessionFileName(t, old.SessionID))); !os.IsNotExist(err) {
		t.Fatalf("stale missing-socket record was not removed: %v", err)
	}
	if _, err := os.Stat(callLog); !os.IsNotExist(err) {
		t.Fatalf("CLI was called despite missing socket: %v", err)
	}
}

func TestLivePanesFailureAndTimeoutReturnNoSessions(t *testing.T) {
	home := t.TempDir()
	panesDir := filepath.Join(home, DirName)
	if err := os.Mkdir(panesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(home, "zentty")
	for _, script := range []string{"#!/bin/sh\nexit 1\n", "#!/bin/sh\nexec /bin/sleep 5\n"} {
		if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		writeTestPane(t, panesDir, testRecord("claude-session", testPane1, filepath.Join(home, "zentty.sock"), cli))
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		live := LivePanes(ctx, panesDir)
		cancel()
		if len(live) != 0 {
			t.Fatalf("failed probe returned live sessions: %v", live)
		}
	}
}

func TestLivePanesWithoutDirectoryIsEmpty(t *testing.T) {
	if got := LivePanes(context.Background(), filepath.Join(t.TempDir(), "missing")); len(got) != 0 {
		t.Fatalf("missing panes directory returned %v", got)
	}
}

func testRecord(sessionID, paneID, socket, cli string) PaneRecord {
	return PaneRecord{SessionID: sessionID, Tool: "claude", PaneID: paneID, Token: testToken, Socket: socket, CLI: cli, UpdatedAt: time.Now().UTC()}
}

func writeTestPane(t *testing.T, panesDir string, record PaneRecord) {
	t.Helper()
	name, err := SessionFileName(record.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(panesDir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustSessionFileName(t *testing.T, sessionID string) string {
	t.Helper()
	name, err := SessionFileName(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return name
}
