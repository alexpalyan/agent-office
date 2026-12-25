package chat

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/statedb"
)

func testPromptQueue(t *testing.T, opts ...QueueOption) (*PromptQueue, *statedb.DB) {
	t.Helper()
	db, err := statedb.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewPromptQueue(db, opts...), db
}

func TestPromptQueueDatabaseFlow(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var expired []string
	q, _ := testPromptQueue(t,
		WithNow(func() time.Time { return now }),
		WithTTL(10*time.Minute),
		WithOnExpire(func(sid string, item QueuedPrompt) { expired = append(expired, sid+":"+item.ID) }),
	)

	sid := "abc-123_def"
	first := q.Add(sid, "fix the test", "Boss")
	second := q.Add(sid, "another test", "")
	if !first.OK || first.Position != 1 || first.Item == nil || !second.OK || second.Position != 2 || second.Item == nil || second.Item.From != "office" {
		t.Fatalf("Add results: first=%+v second=%+v", first, second)
	}
	claimed, err := q.Claim(sid)
	if err != nil || claimed == nil || claimed.ID != first.Item.ID || claimed.Text != "fix the test" {
		t.Fatalf("first Claim = %+v err=%v", claimed, err)
	}
	items, err := q.List(sid)
	if err != nil || len(items) != 1 || items[0].ID != second.Item.ID {
		t.Fatalf("pending List = %+v err=%v", items, err)
	}
	if got, err := q.Claim(sid); err != nil || got == nil || got.ID != second.Item.ID {
		t.Fatalf("second Claim = %+v err=%v", got, err)
	}
	if got, err := q.Claim(sid); err != nil || got != nil {
		t.Fatalf("Claim after delivery = %+v err=%v", got, err)
	}

	for i := 0; i < MaxQueuedPerSession; i++ {
		if result := q.Add(sid, "msg", "Boss"); !result.OK {
			t.Fatalf("add #%d failed: %+v", i, result)
		}
	}
	if result := q.Add(sid, "overflow", "Boss"); result.OK || result.Reason != "full" {
		t.Fatalf("expected full error, got %+v", result)
	}
	now = now.Add(11 * time.Minute)
	if count, err := q.Prune(); err != nil || count != MaxQueuedPerSession {
		t.Fatalf("Prune = %d err=%v, want %d", count, err, MaxQueuedPerSession)
	}
	if len(expired) != MaxQueuedPerSession {
		t.Fatalf("expired callbacks = %d, want %d", len(expired), MaxQueuedPerSession)
	}

	if result := q.Add("../bad", "hi", "Boss"); result.OK || result.Reason != "bad-session" {
		t.Fatalf("expected bad-session, got %+v", result)
	}
	if result := q.Add("codex:../escape", "hi", "Boss"); result.OK || result.Reason != "bad-session" {
		t.Fatalf("expected bad-session for codex traversal, got %+v", result)
	}
	if result := q.Add("codex:", "hi", "Boss"); result.OK || result.Reason != "bad-session" {
		t.Fatalf("expected bad-session for empty codex id, got %+v", result)
	}
	if result := q.Add(sid, strings.Repeat("a", MaxPromptLen+1), "Boss"); result.OK || result.Reason != "too-long" {
		t.Fatalf("expected too-long, got %+v", result)
	}
	if result := q.Add(sid, "  \n", "Boss"); result.OK || result.Reason != "empty" {
		t.Fatalf("expected empty, got %+v", result)
	}
	if result := NewPromptQueue(nil).Add(sid, "hi", "Boss"); result.OK || result.Reason != "unavailable" || result.Err == nil {
		t.Fatalf("nil database Add = %+v, want unavailable error", result)
	}
}

func TestPromptQueueRequeueReturnsClaimedItemToFront(t *testing.T) {
	q, _ := testPromptQueue(t)
	sid := "codex:thread-1"
	first := q.Add(sid, "first", "Boss")
	second := q.Add(sid, "second", "Boss")
	claimed, err := q.Claim(sid)
	if err != nil || claimed == nil || claimed.ID != first.Item.ID {
		t.Fatalf("Claim() = %+v err=%v, want first item", claimed, err)
	}
	if ok, err := q.Requeue(sid, *claimed); err != nil || !ok {
		t.Fatalf("Requeue() = %v err=%v", ok, err)
	}
	items, err := q.List(sid)
	if err != nil || len(items) != 2 || items[0].ID != first.Item.ID || items[1].ID != second.Item.ID || items[0].QueuedAt != first.Item.QueuedAt {
		t.Fatalf("List() = %+v err=%v, want original FIFO order and timestamp", items, err)
	}
	if ok, err := q.Requeue(sid, *claimed); err != nil || !ok {
		t.Fatalf("idempotent Requeue() = %v err=%v", ok, err)
	}
	items, err = q.List(sid)
	if err != nil || len(items) != 2 {
		t.Fatalf("duplicate Requeue added an item: %+v err=%v", items, err)
	}
}

func TestPromptQueueDropRemovesPendingAndClaimedRows(t *testing.T) {
	q, _ := testPromptQueue(t)
	sid := "session-drop"
	first := q.Add(sid, "first", "Boss")
	second := q.Add(sid, "second", "Boss")
	claimed, err := q.Claim(sid)
	if err != nil || claimed == nil || claimed.ID != first.Item.ID {
		t.Fatalf("Claim() = %+v err=%v", claimed, err)
	}
	if n, err := q.Drop(sid); err != nil || n != 2 {
		t.Fatalf("Drop() = %d err=%v, want 2", n, err)
	}
	if _, err := q.Requeue(sid, QueuedPrompt{ID: second.Item.ID, Text: second.Item.Text, QueuedAt: second.Item.QueuedAt}); err != nil {
		t.Fatal(err)
	}
	if items, err := q.List(sid); err != nil || len(items) != 0 {
		t.Fatalf("List after Drop() = %+v err=%v", items, err)
	}
}

func TestPromptQueueConcurrentClaimIsExactlyOnce(t *testing.T) {
	q, _ := testPromptQueue(t)
	const sid = "codex:concurrent-queue"
	for i := 0; i < MaxQueuedPerSession; i++ {
		if result := q.Add(sid, "prompt", "Boss"); !result.OK {
			t.Fatalf("Add #%d: %+v", i, result)
		}
	}
	var mu sync.Mutex
	claimed := map[string]bool{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				item, err := q.Claim(sid)
				if err != nil {
					t.Errorf("Claim: %v", err)
					return
				}
				if item == nil {
					return
				}
				mu.Lock()
				if claimed[item.ID] {
					t.Errorf("duplicate claim %s", item.ID)
				}
				claimed[item.ID] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(claimed) != MaxQueuedPerSession {
		t.Fatalf("claimed %d prompts, want %d", len(claimed), MaxQueuedPerSession)
	}
}

func TestPromptQueueRestartKeepsFreshAndPrunesExpired(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	q, db := testPromptQueue(t, WithNow(func() time.Time { return now }))
	fresh := q.Add("restart-session", "fresh", "Boss")
	if !fresh.OK {
		t.Fatal(fresh)
	}
	if err := db.PutPrompt(statedb.Prompt{ID: "expired-id", SessionID: "restart-session", Text: "expired", FromWho: "Boss", CreatedAt: now.Add(-PromptTTL).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	restarted := NewPromptQueue(db, WithNow(func() time.Time { return now }))
	items, err := restarted.List("restart-session")
	if err != nil || len(items) != 1 || items[0].ID != fresh.Item.ID {
		t.Fatalf("queue after restart = %+v err=%v", items, err)
	}
	if _, err := db.GetPrompt("expired-id"); err == nil {
		t.Fatal("expired prompt was not pruned")
	}
}

func TestPromptQueueClaimConsumesPromptAndInterruptTogether(t *testing.T) {
	home := t.TempDir()
	db, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	q := NewPromptQueue(db)
	sid := "codex:claim-with-interrupt"
	added := q.Add(sid, "queued prompt", "Boss")
	if !added.OK {
		t.Fatal(added)
	}
	if err := db.PutInterrupt(statedb.Interrupt{SessionID: sid, CreatedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	interrupt, item, err := q.ClaimWithInterrupt(sid)
	if err != nil || !interrupt || item == nil || item.ID != added.Item.ID {
		t.Fatalf("ClaimWithInterrupt() = (%v, %+v, %v)", interrupt, item, err)
	}
	interrupt, item, err = q.ClaimWithInterrupt(sid)
	if err != nil || interrupt || item != nil {
		t.Fatalf("second ClaimWithInterrupt() = (%v, %+v, %v), want empty", interrupt, item, err)
	}
	items, err := q.List(sid)
	if err != nil || len(items) != 0 {
		t.Fatalf("pending prompts after claim = %+v err=%v", items, err)
	}
	if _, err := db.GetInterrupt(sid); err == nil {
		t.Fatal("interrupt remained after claim")
	}
	for _, name := range []string{"prompt-queue", "interrupt-queue"} {
		if _, err := os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
			t.Fatalf("legacy queue directory %q exists or cannot be checked: %v", name, err)
		}
	}
}
