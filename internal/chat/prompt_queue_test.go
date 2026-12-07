package chat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPromptQueueFlow(t *testing.T) {
	dir := filepath.Join(t.TempDir(), MarkerDirName)
	now := time.Unix(1_700_000_000, 0)
	var expired []string

	q := NewPromptQueue(
		dir,
		WithNow(func() time.Time { return now }),
		WithTTL(10*time.Minute),
		WithOnExpire(func(sid string, item QueuedPrompt) {
			expired = append(expired, sid+":"+item.ID)
		}),
	)

	sid := "abc-123_def"
	res := q.Add(sid, "fix the test", "Boss")
	if !res.OK || res.Position != 1 || res.Item == nil {
		t.Fatalf("unexpected Add result: %+v", res)
	}

	markerPath := filepath.Join(dir, sid)
	st, err := os.Stat(markerPath)
	if err != nil {
		t.Fatalf("marker file missing: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("marker perm = %o, want 0600", st.Mode().Perm())
	}

	// Claim pops the item and removes the marker when empty.
	claimed := q.Claim(sid)
	if claimed == nil || claimed.Text != "fix the test" {
		t.Fatalf("unexpected Claim result: %+v", claimed)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected marker to be removed after last claim")
	}

	// Enforce MaxQueuedPerSession = 5.
	for i := 0; i < MaxQueuedPerSession; i++ {
		if r := q.Add(sid, "msg", "Boss"); !r.OK {
			t.Fatalf("add #%d failed: %+v", i, r)
		}
	}
	if r := q.Add(sid, "overflow", "Boss"); r.OK || r.Reason != "full" {
		t.Fatalf("expected full error, got %+v", r)
	}

	// Enforce TTL expiration.
	now = now.Add(11 * time.Minute)
	if n := q.Prune(); n != MaxQueuedPerSession {
		t.Fatalf("Prune = %d, want %d", n, MaxQueuedPerSession)
	}
	if len(expired) != MaxQueuedPerSession {
		t.Fatalf("expired callbacks = %d, want %d", len(expired), MaxQueuedPerSession)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected marker removed after prune")
	}

	// Validation checks.
	if r := q.Add("../bad", "hi", "Boss"); r.OK || r.Reason != "bad-session" {
		t.Fatalf("expected bad-session, got %+v", r)
	}
	if r := q.Add("codex:../escape", "hi", "Boss"); r.OK || r.Reason != "bad-session" {
		t.Fatalf("expected bad-session for codex traversal, got %+v", r)
	}
	if r := q.Add("codex:", "hi", "Boss"); r.OK || r.Reason != "bad-session" {
		t.Fatalf("expected bad-session for empty codex id, got %+v", r)
	}
	if r := q.Add(sid, strings.Repeat("a", MaxPromptLen+1), "Boss"); r.OK || r.Reason != "too-long" {
		t.Fatalf("expected too-long, got %+v", r)
	}

	// Codex prefixed session ID uses safe marker filename without ':' inside dir.
	codexSID := "codex:019d8f4a-1234"
	res = q.Add(codexSID, "continue codex", "Boss")
	if !res.OK || res.Item == nil {
		t.Fatalf("Add(%q) failed: %+v", codexSID, res)
	}
	codexMarker, ok := MarkerPath(dir, codexSID)
	if !ok || filepath.Dir(codexMarker) != filepath.Clean(dir) || filepath.Base(codexMarker) != "codex.019d8f4a-1234" {
		t.Fatalf("unexpected MarkerPath = (%q, %v)", codexMarker, ok)
	}
	if _, err := os.Stat(codexMarker); err != nil {
		t.Fatalf("expected codex marker file at %s: %v", codexMarker, err)
	}
	if got := q.Claim(codexSID); got == nil || got.Text != "continue codex" {
		t.Fatalf("first Claim(%q) = %+v", codexSID, got)
	}
	if got := q.Claim(codexSID); got != nil {
		t.Fatalf("second Claim(%q) must be nil, got %+v", codexSID, got)
	}
	if _, err := os.Stat(codexMarker); !os.IsNotExist(err) {
		t.Fatalf("expected codex marker to be removed after claim")
	}
}

func TestPromptQueueRequeueReturnsClaimedItemToFront(t *testing.T) {
	q := NewPromptQueue(filepath.Join(t.TempDir(), MarkerDirName))
	first := q.Add("codex:thread-1", "first", "Boss")
	second := q.Add("codex:thread-1", "second", "Boss")
	claimed := q.Claim("codex:thread-1")
	if claimed == nil || claimed.ID != first.Item.ID {
		t.Fatalf("Claim() = %+v, want first item", claimed)
	}
	if !q.Requeue("codex:thread-1", *claimed) {
		t.Fatal("Requeue() returned false")
	}
	items := q.List("codex:thread-1")
	if len(items) != 2 || items[0].ID != first.Item.ID || items[1].ID != second.Item.ID {
		t.Fatalf("List() = %+v, want original FIFO order", items)
	}
}
