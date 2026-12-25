package chat

import (
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/statedb"
)

const (
	MaxQueuedPerSession = 5
	MaxPromptLen        = 2000
	PromptTTL           = 60 * time.Minute
)

var SessionIDPattern = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9_-]{0,31}/)?(?:(?:codex|antigravity|gemini):)?[A-Za-z0-9_-]{1,80}$`)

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
	Reason   string // "bad-session" | "empty" | "too-long" | "full" | "unavailable"
	Item     *QueuedPrompt
	Position int
	Err      error
}

// PromptQueue serializes queue policy while storing all items in state.db.
type PromptQueue struct {
	mu            sync.Mutex
	db            *statedb.DB
	now           func() time.Time
	ttl           time.Duration
	maxPerSession int
	onExpire      func(sessionID string, item QueuedPrompt)
}

// NewPromptQueue creates a prompt queue backed by state.db.
func NewPromptQueue(db *statedb.DB, opts ...QueueOption) *PromptQueue {
	q := &PromptQueue{db: db, now: time.Now, ttl: PromptTTL, maxPerSession: MaxQueuedPerSession}
	for _, opt := range opts {
		opt(q)
	}
	return q
}

type QueueOption func(*PromptQueue)

func WithNow(fn func() time.Time) QueueOption { return func(q *PromptQueue) { q.now = fn } }
func WithTTL(ttl time.Duration) QueueOption   { return func(q *PromptQueue) { q.ttl = ttl } }
func WithOnExpire(fn func(sessionID string, item QueuedPrompt)) QueueOption {
	return func(q *PromptQueue) { q.onExpire = fn }
}

// WellFormed replaces invalid UTF-8 sequences with U+FFFD so HMAC bytes match Python/Node.
func WellFormed(text string) string { return strings.ToValidUTF8(text, "\uFFFD") }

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
	if q == nil || q.db == nil {
		return AddResult{Reason: "unavailable", Err: errors.New("prompt queue unavailable")}
	}
	if from == "" {
		from = "office"
	}
	if len(from) > 80 {
		from = from[:80]
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, err := q.pruneLocked(sessionID); err != nil {
		return AddResult{Reason: "unavailable", Err: err}
	}
	id, err := auth.RandomHex(8)
	if err != nil {
		return AddResult{Reason: "unavailable", Err: err}
	}
	item := QueuedPrompt{ID: id, Text: WellFormed(text), From: from, QueuedAt: q.now().UnixMilli()}
	position, err := q.db.AddPrompt(promptToRecord(sessionID, item), q.maxPerSession, q.now().Add(-q.ttl).UnixMilli())
	if errors.Is(err, statedb.ErrPromptQueueFull) {
		return AddResult{Reason: "full"}
	}
	if err != nil {
		return AddResult{Reason: "unavailable", Err: err}
	}
	return AddResult{OK: true, Item: &item, Position: position}
}

func (q *PromptQueue) Claim(sessionID string) (*QueuedPrompt, error) {
	if !SessionIDPattern.MatchString(sessionID) {
		return nil, errors.New("bad-session")
	}
	if q == nil || q.db == nil {
		return nil, errors.New("prompt queue unavailable")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, err := q.pruneLocked(sessionID); err != nil {
		return nil, err
	}
	p, err := q.db.Claim(sessionID)
	if errors.Is(err, statedb.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	item := promptFromRecord(*p)
	return &item, nil
}

// ClaimWithInterrupt atomically consumes the session's pending prompt and
// interrupt for the signed hook response.
func (q *PromptQueue) ClaimWithInterrupt(sessionID string) (bool, *QueuedPrompt, error) {
	if !SessionIDPattern.MatchString(sessionID) {
		return false, nil, errors.New("bad-session")
	}
	if q == nil || q.db == nil {
		return false, nil, errors.New("prompt queue unavailable")
	}
	interrupt, prompt, err := q.db.ClaimPromptAndInterrupt(sessionID, q.now().Add(-q.ttl).UnixMilli())
	if err != nil || prompt == nil {
		return interrupt, nil, err
	}
	item := promptFromRecord(*prompt)
	return interrupt, &item, nil
}

func (q *PromptQueue) Requeue(sessionID string, item QueuedPrompt) (bool, error) {
	if !SessionIDPattern.MatchString(sessionID) || item.ID == "" || item.Text == "" {
		return false, nil
	}
	if q == nil || q.db == nil {
		return false, errors.New("prompt queue unavailable")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, err := q.pruneLocked(sessionID); err != nil {
		return false, err
	}
	return q.db.RequeuePrompt(promptToRecord(sessionID, item))
}

func (q *PromptQueue) List(sessionID string) ([]QueuedPrompt, error) {
	if !SessionIDPattern.MatchString(sessionID) {
		return nil, errors.New("bad-session")
	}
	if q == nil || q.db == nil {
		return nil, errors.New("prompt queue unavailable")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, err := q.pruneLocked(sessionID); err != nil {
		return nil, err
	}
	stored, err := q.db.ListPrompts(sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]QueuedPrompt, 0, len(stored))
	for _, item := range stored {
		out = append(out, promptFromRecord(item))
	}
	return out, nil
}

func (q *PromptQueue) Drop(sessionID string) (int, error) {
	if !SessionIDPattern.MatchString(sessionID) {
		return 0, errors.New("bad-session")
	}
	if q == nil || q.db == nil {
		return 0, errors.New("prompt queue unavailable")
	}
	return q.db.DropPrompts(sessionID)
}

func (q *PromptQueue) Prune() (int, error) {
	if q == nil || q.db == nil {
		return 0, errors.New("prompt queue unavailable")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	expired, err := q.pruneLocked("")
	return len(expired), err
}

func (q *PromptQueue) pruneLocked(sessionID string) ([]statedb.Prompt, error) {
	expired, err := q.db.PrunePrompts(q.now().Add(-q.ttl).UnixMilli(), sessionID)
	if err != nil {
		return nil, err
	}
	if q.onExpire != nil {
		for _, item := range expired {
			q.onExpire(item.SessionID, promptFromRecord(item))
		}
	}
	return expired, nil
}

func promptToRecord(sessionID string, item QueuedPrompt) statedb.Prompt {
	return statedb.Prompt{ID: item.ID, SessionID: sessionID, Text: item.Text, FromWho: item.From, CreatedAt: item.QueuedAt}
}

func promptFromRecord(item statedb.Prompt) QueuedPrompt {
	return QueuedPrompt{ID: item.ID, Text: item.Text, From: item.FromWho, QueuedAt: item.CreatedAt}
}
