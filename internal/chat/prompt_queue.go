package chat

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alexpalyan/agent-office/internal/auth"
)

const (
	MaxQueuedPerSession = 5
	MaxPromptLen        = 2000
	PromptTTL           = 60 * time.Minute
	MarkerDirName       = "prompt-queue"
)

var (
	// SessionIDPattern matches Claude session IDs, prefixed tool IDs (e.g. codex:<id>),
	// and client-scoped IDs (e.g. work/<id> or work/codex:<id>).
	SessionIDPattern = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9_-]{0,31}/)?(?:(?:codex|antigravity|gemini):)?[A-Za-z0-9_-]{1,80}$`)
	markerFileRe     = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9_-]{0,31}@)?(?:(?:codex|antigravity|gemini)\.)?[A-Za-z0-9_-]{1,80}$`)
)

// MarkerFileName returns a filesystem-safe marker filename for sessionID, or "" if invalid.
// Client prefixes replace "/" with "@" and tool prefixes replace ":" with "." so they cannot
// collide with plain session IDs or contain ":"/path separators.
func MarkerFileName(sessionID string) string {
	if !SessionIDPattern.MatchString(sessionID) {
		return ""
	}
	name := strings.ReplaceAll(strings.ReplaceAll(sessionID, "/", "@"), ":", ".")
	if !markerFileRe.MatchString(name) || name == "." || name == ".." {
		return ""
	}
	return name
}

// MarkerPath returns the safe marker file path inside dir for sessionID.
func MarkerPath(dir, sessionID string) (string, bool) {
	if dir == "" {
		return "", false
	}
	name := MarkerFileName(sessionID)
	if name == "" {
		return "", false
	}
	cleanDir := filepath.Clean(dir)
	joined := filepath.Join(cleanDir, name)
	if filepath.Dir(joined) != cleanDir || filepath.Base(joined) != name {
		return "", false
	}
	return joined, true
}

// QueuedPrompt represents a single prompt waiting for a session's next Stop hook.
type QueuedPrompt struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	From     string `json:"from"`
	QueuedAt int64  `json:"queuedAt"`
}

// AddResult describes the outcome of PromptQueue.Add.
type AddResult struct {
	OK       bool
	Reason   string // "bad-session" | "empty" | "too-long" | "full"
	Item     *QueuedPrompt
	Position int
}

// PromptQueue manages in-memory per-session prompts and their empty 0600 marker files.
type PromptQueue struct {
	mu            sync.Mutex
	dir           string
	now           func() time.Time
	ttl           time.Duration
	maxPerSession int
	onExpire      func(sessionID string, item QueuedPrompt)
	queues        map[string][]QueuedPrompt
}

// NewPromptQueue creates a PromptQueue whose marker files live under dir.
func NewPromptQueue(dir string, opts ...QueueOption) *PromptQueue {
	q := &PromptQueue{
		dir:           dir,
		now:           time.Now,
		ttl:           PromptTTL,
		maxPerSession: MaxQueuedPerSession,
		queues:        make(map[string][]QueuedPrompt),
	}
	for _, opt := range opts {
		opt(q)
	}
	return q
}

// QueueOption customizes a PromptQueue (primarily for tests).
type QueueOption func(*PromptQueue)

// WithNow overrides the clock function.
func WithNow(fn func() time.Time) QueueOption {
	return func(q *PromptQueue) { q.now = fn }
}

// WithTTL overrides the prompt expiration TTL.
func WithTTL(ttl time.Duration) QueueOption {
	return func(q *PromptQueue) { q.ttl = ttl }
}

// WithOnExpire registers a callback invoked when an undelivered prompt expires.
func WithOnExpire(fn func(sessionID string, item QueuedPrompt)) QueueOption {
	return func(q *PromptQueue) { q.onExpire = fn }
}

// WellFormed replaces invalid UTF-8 sequences with U+FFFD so HMAC bytes match Python/Node.
func WellFormed(text string) string {
	return strings.ToValidUTF8(text, "\uFFFD")
}

// Add queues text for sessionID, creating the empty marker file.
func (q *PromptQueue) Add(sessionID, text, from string) AddResult {
	if !SessionIDPattern.MatchString(sessionID) {
		return AddResult{Reason: "bad-session"}
	}
	if strings.TrimSpace(text) == "" {
		return AddResult{Reason: "empty"}
	}
	if utf8.RuneCountInString(text) > MaxPromptLen {
		return AddResult{Reason: "too-long"}
	}
	if from == "" {
		from = "office"
	}
	if len(from) > 80 {
		from = from[:80]
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	q.pruneLocked(sessionID)
	items := q.queues[sessionID]
	if len(items) >= q.maxPerSession {
		return AddResult{Reason: "full"}
	}

	id, err := auth.RandomHex(8)
	if err != nil {
		id = "0000000000000000"
	}
	item := QueuedPrompt{
		ID:       id,
		Text:     WellFormed(text),
		From:     from,
		QueuedAt: q.now().UnixMilli(),
	}
	items = append(items, item)
	q.queues[sessionID] = items
	q.syncMarkerLocked(sessionID)
	return AddResult{OK: true, Item: &item, Position: len(items)}
}

// Claim pops and returns the oldest live prompt for sessionID, or nil if none.
func (q *PromptQueue) Claim(sessionID string) *QueuedPrompt {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.pruneLocked(sessionID)
	items := q.queues[sessionID]
	if len(items) == 0 {
		return nil
	}
	item := items[0]
	if len(items) == 1 {
		delete(q.queues, sessionID)
	} else {
		q.queues[sessionID] = items[1:]
	}
	q.syncMarkerLocked(sessionID)
	return &item
}

// Requeue places a previously claimed prompt at the front of its session queue.
// It intentionally preserves accepted work even if concurrent Adds filled the queue.
func (q *PromptQueue) Requeue(sessionID string, item QueuedPrompt) bool {
	if !SessionIDPattern.MatchString(sessionID) || item.ID == "" || item.Text == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(sessionID)
	items := q.queues[sessionID]
	for _, existing := range items {
		if existing.ID == item.ID {
			return true
		}
	}
	q.queues[sessionID] = append([]QueuedPrompt{item}, items...)
	q.syncMarkerLocked(sessionID)
	return true
}

// List returns copies of all live prompts waiting for sessionID.
func (q *PromptQueue) List(sessionID string) []QueuedPrompt {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.pruneLocked(sessionID)
	items := q.queues[sessionID]
	out := make([]QueuedPrompt, len(items))
	copy(out, items)
	return out
}

// Drop removes all prompts for sessionID and deletes its marker file.
func (q *PromptQueue) Drop(sessionID string) int {
	q.mu.Lock()
	defer q.mu.Unlock()

	n := len(q.queues[sessionID])
	delete(q.queues, sessionID)
	q.syncMarkerLocked(sessionID)
	return n
}

// Prune drops expired prompts across all sessions and returns the count removed.
func (q *PromptQueue) Prune() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.pruneLocked("")
}

// ClearMarkers removes all session marker files from the marker directory.
func (q *PromptQueue) ClearMarkers() {
	entries, err := os.ReadDir(q.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if markerFileRe.MatchString(e.Name()) {
			_ = os.Remove(filepath.Join(q.dir, e.Name()))
		}
	}
}

func (q *PromptQueue) pruneLocked(only string) int {
	cutoff := q.now().UnixMilli() - q.ttl.Milliseconds()
	gone := 0
	for sid, items := range q.queues {
		if only != "" && sid != only {
			continue
		}
		var keep []QueuedPrompt
		for _, item := range items {
			if item.QueuedAt > cutoff {
				keep = append(keep, item)
			} else {
				gone++
				if q.onExpire != nil {
					q.onExpire(sid, item)
				}
			}
		}
		if len(keep) == len(items) {
			continue
		}
		if len(keep) > 0 {
			q.queues[sid] = keep
		} else {
			delete(q.queues, sid)
		}
		q.syncMarkerLocked(sid)
	}
	return gone
}

func (q *PromptQueue) syncMarkerLocked(sessionID string) {
	markerPath, ok := MarkerPath(q.dir, sessionID)
	if !ok {
		return
	}
	if len(q.queues[sessionID]) > 0 {
		_ = auth.EnsureDirPrivate(q.dir)
		_ = os.WriteFile(markerPath, nil, 0o600)
	} else {
		_ = os.Remove(markerPath)
	}
}
