package agy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseLogLineCancellation(t *testing.T) {
	const id = "0dbb9062-8eef-4391-88ea-8bbbd3432d82"
	lines := []string{
		"I1209 22:58:13.248386 2037 conversation_manager.go:2685] Cancelling in-progress response for conversation " + id,
		"I1209 22:58:13.248459 2037 server.go:2789] Cancelling conversation " + id + " (killBackgroundTasks=false)",
		"I1209 22:58:13.248744 2037 rpcs_backend.go:916] CancelCascadeInvocation requested: cascade_id=\"" + id + "\" kill_background_tasks=false client=terminal",
		"I1209 22:58:13.248798 2037 cascade_manager.go:2968] Cancel requested for cascade " + id + " (kill_background_tasks=false)",
	}
	for i, line := range lines[:len(lines)-1] {
		if got := ParseLogLine(line); got != nil {
			t.Errorf("line %d unexpectedly parsed as %+v", i, got)
		}
	}
	got := ParseLogLine(lines[len(lines)-1])
	if got == nil || got.Kind != "cancelled" || got.ConversationID != id {
		t.Fatalf("cancel line parsed as %+v", got)
	}
	for _, line := range []string{
		"I1209 22:58:13.248798 2037 cascade_manager.go:2968] Cancel requested for cascade not-a-uuid (kill_background_tasks=false)",
		"I1209 22:58:13.248798 2037 cascade_manager.go:2968] unrelated cancellation for cascade " + id,
	} {
		if got := ParseLogLine(line); got != nil {
			t.Errorf("non-cancel line unexpectedly parsed as %+v", got)
		}
	}
}

func TestParseLsofOutput(t *testing.T) {
	byName := map[string]string{
		"conv-1.lock": "conv-1",
		"conv-2.lock": "conv-2",
		"conv-3.lock": "conv-3",
	}
	stdout := strings.Join([]string{
		"p100",
		"cagy",
		"n/home/me/.gemini/antigravity-cli/presence/conv-1.lock",
		"p200",
		"ccat",
		"n/home/me/.gemini/antigravity-cli/presence/conv-2.lock",
		"p300",
		"n/home/me/.gemini/antigravity-cli/presence/conv-3.lock", // p300 reset cmd, no c line
	}, "\n")

	live := ParseLsofOutput(stdout, byName)
	if !live["conv-1"] {
		t.Fatalf("expected conv-1 to be live for cmd=agy")
	}
	if live["conv-2"] || live["conv-3"] {
		t.Fatalf("expected conv-2 (cat) and conv-3 (reset cmd) not to be live, got %+v", live)
	}
}

func TestAgyLogWatcherOldFileNoHistoryReplay(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "cli-old.log")
	oldContent := "I1126 10:00:00 log.go:1] Tool confirmation for conversation old-conv step 1 approved=true\n"
	if err := os.WriteFile(logPath, []byte(oldContent), 0o600); err != nil {
		t.Fatal(err)
	}
	// Make the file older than DefaultLogRecent (10m) before watcher starts.
	oldTime := time.Now().Add(-30 * time.Minute)
	if err := os.Chtimes(logPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	var entries []LogEntry
	w := NewLogWatcher(dir, func() bool { return true }, func(e LogEntry) {
		entries = append(entries, e)
	})
	w.mu.Lock()
	w.startedAt = time.Now()
	w.seedExistingLocked()
	w.mu.Unlock()

	// Scan() before any append must not drop the old file from w.files.
	w.Scan()

	// Append a new line to the old file; only the new line must be emitted, never oldContent.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("I1126 12:00:02 log.go:3] Tool confirmation for conversation new-conv step 5 approved=true\n")
	_ = f.Close()

	w.Scan()
	if len(entries) != 1 || entries[0].ConversationID != "new-conv" || entries[0].Step != 5 {
		t.Fatalf("expected only new-conv from old file append, got %+v", entries)
	}
}

func TestAgyLogWatcherSecurityAndParsing(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "cli-123.log")
	if err := os.WriteFile(logPath, []byte("I1126 12:00:00 log.go:1] old line\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Symlink escaping dir must be ignored.
	outside := filepath.Join(t.TempDir(), "outside.log")
	_ = os.WriteFile(outside, []byte("I1126 12:00:01 log.go:2] Tool confirmation for conversation c1 step 1 approved=true\n"), 0o600)
	_ = os.Symlink(outside, filepath.Join(dir, "cli-symlink.log"))

	var entries []LogEntry
	w := NewLogWatcher(dir, func() bool { return true }, func(e LogEntry) {
		entries = append(entries, e)
	})
	w.mu.Lock()
	w.startedAt = time.Now()
	w.seedExistingLocked()
	w.mu.Unlock()

	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("I1126 12:00:02 log.go:3] Tool confirmation for conversation conv-1 step 5 approved=true\n")
	_ = f.Close()

	w.Scan()
	if len(entries) != 1 || entries[0].ConversationID != "conv-1" || entries[0].Step != 5 || !entries[0].Approved {
		t.Fatalf("unexpected parsed log entries: %+v", entries)
	}

	// Huge append exceeding MaxLogReadBytes should not panic or OOM.
	huge := strings.Repeat("x", MaxLogReadBytes+1024) + "\nI1126 12:00:03 log.go:4] Surfacing tool confirmation: \"Bash\" at step 7\n"
	f2, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f2.WriteString(huge)
	_ = f2.Close()

	w.Scan()
	if len(entries) != 2 || entries[1].Kind != "surfacing" || entries[1].Step != 7 {
		t.Fatalf("expected surfacing entry after capped read, got %+v", entries)
	}
}
