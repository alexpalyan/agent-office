package perms

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	DefaultWaitMs    = 15_000
	DefaultWaitMaxMs = 10 * 60_000
	PollMs           = 20_000
	MaxLongPollS     = 30
	ResolvedKeepMs   = 60_000
)

// PermissionRecord represents a pending or resolved tool permission dialog.
type PermissionRecord struct {
	ID           string `json:"id"`
	SessionID    string `json:"sessionId"`
	Origin       string `json:"origin,omitempty"`
	ToolName     string `json:"toolName"`
	Summary      string `json:"summary"`
	Detail       string `json:"detail"`
	Suggestions  []any  `json:"suggestions"`
	CallKey      string `json:"callKey,omitempty"`
	AgentID      string `json:"agentId,omitempty"`
	Project      string `json:"project,omitempty"`
	CWD          string `json:"cwd,omitempty"`
	SessionTitle string `json:"sessionTitle,omitempty"`
	Status       string `json:"status"` // pending | allowed | denied | resolved_elsewhere | expired
	Decision     string `json:"decision,omitempty"`
	DecidedBy    string `json:"decidedBy,omitempty"` // office | terminal | timeout
	CreatedAt    int64  `json:"createdAt"`
	Deadline     int64  `json:"deadline"`
	Nonce        string `json:"-"`
}

// CreateInput holds fields for creating a pending permission.
type CreateInput struct {
	SessionID    string
	Origin       string
	ToolName     string
	Summary      string
	Detail       string
	Suggestions  []any
	CallKey      string
	AgentID      string
	Project      string
	CWD          string
	SessionTitle string
	Nonce        string
	WaitMs       int64
}

// MarshalJSON ensures nil Suggestions always marshals as [] rather than null.
func (r PermissionRecord) MarshalJSON() ([]byte, error) {
	type alias PermissionRecord
	a := alias(r)
	if a.Suggestions == nil {
		a.Suggestions = []any{}
	}
	return json.Marshal(a)
}

// RedactPermission removes detail, suggestions, and callKey for unauthenticated callers.
func RedactPermission(rec PermissionRecord) PermissionRecord {
	rec.Detail = ""
	rec.Suggestions = []any{}
	rec.CallKey = ""
	return rec
}

// ValidDecision reports whether d is an office permission decision or Codex terminal handoff.
func ValidDecision(d string) bool {
	return d == "allow" || d == "allow-remember" || d == "deny" || d == "terminal"
}

type entry struct {
	rec     PermissionRecord
	waiters []chan struct{}
	timer   *time.Timer
}

// Store manages pending permission dialogs and long-poll waiters.
type Store struct {
	mu        sync.Mutex
	records   map[string]*entry
	broadcast func(any)
	now       func() time.Time
}

// NewStore creates a permission Store.
func NewStore(broadcast func(any)) *Store {
	return &Store{
		records:   make(map[string]*entry),
		broadcast: broadcast,
		now:       time.Now,
	}
}

// WaitInfo is the polling hint returned by /event and /hook/* when a permission wait opens.
type WaitInfo struct {
	PollMs   int64 `json:"pollMs"`
	Deadline int64 `json:"deadline"`
}

// Create opens a new pending permission record and broadcasts permission_request.
func (s *Store) Create(in CreateInput) (PermissionRecord, WaitInfo) {
	nowMs := s.now().UnixMilli()
	waitMs := in.WaitMs
	if waitMs <= 0 {
		waitMs = DefaultWaitMs
	}
	suggestions := in.Suggestions
	if suggestions == nil {
		suggestions = []any{}
	}
	id := randomHex(8)
	rec := PermissionRecord{
		ID:           id,
		SessionID:    in.SessionID,
		Origin:       in.Origin,
		ToolName:     in.ToolName,
		Summary:      in.Summary,
		Detail:       in.Detail,
		Suggestions:  suggestions,
		CallKey:      in.CallKey,
		AgentID:      in.AgentID,
		Project:      in.Project,
		CWD:          in.CWD,
		SessionTitle: in.SessionTitle,
		Status:       "pending",
		CreatedAt:    nowMs,
		Deadline:     nowMs + waitMs,
		Nonce:        in.Nonce,
	}

	e := &entry{rec: rec}
	e.timer = time.AfterFunc(time.Duration(waitMs)*time.Millisecond, func() {
		s.resolve(id, "expired", "timeout", "")
	})

	s.mu.Lock()
	s.records[id] = e
	s.mu.Unlock()

	if s.broadcast != nil {
		s.broadcast(map[string]any{
			"type":       "permission_request",
			"permission": rec,
			"timestamp":  nowMs,
		})
	}
	return rec, WaitInfo{PollMs: PollMs, Deadline: rec.Deadline}
}

// Get returns a copy of the permission record if it exists.
func (s *Store) Get(id string) (PermissionRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.records[id]
	if !ok {
		return PermissionRecord{}, false
	}
	return e.rec, true
}

// Pending returns all currently pending permission records.
func (s *Store) Pending() []PermissionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PermissionRecord, 0)
	for _, e := range s.records {
		if e.rec.Status == "pending" {
			out = append(out, e.rec)
		}
	}
	return out
}

// WaitFor blocks until id is no longer pending, waitDur elapses, or ctx is canceled.
func (s *Store) WaitFor(ctx context.Context, id string, waitDur time.Duration) (PermissionRecord, bool) {
	if waitDur < 0 {
		waitDur = 0
	}
	if max := time.Duration(MaxLongPollS) * time.Second; waitDur > max {
		waitDur = max
	}

	s.mu.Lock()
	e, ok := s.records[id]
	if !ok {
		s.mu.Unlock()
		return PermissionRecord{}, false
	}
	if e.rec.Status != "pending" || waitDur == 0 {
		rec := e.rec
		s.mu.Unlock()
		return rec, true
	}
	ch := make(chan struct{}, 1)
	e.waiters = append(e.waiters, ch)
	s.mu.Unlock()

	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok = s.records[id]
	if !ok {
		return PermissionRecord{}, false
	}
	return e.rec, true
}

// Decide applies an office permission decision or Codex terminal handoff to a pending permission.
// Returns HTTP status code (200, 400, 404, 409) and error message if any.
func (s *Store) Decide(id, decision string) (PermissionRecord, int, string) {
	if !ValidDecision(decision) {
		return PermissionRecord{}, 400, "decision must be allow, allow-remember, deny, or terminal"
	}
	s.mu.Lock()
	e, ok := s.records[id]
	if !ok {
		s.mu.Unlock()
		return PermissionRecord{}, 404, "Unknown permission"
	}
	if e.rec.Status != "pending" {
		rec := e.rec
		s.mu.Unlock()
		return rec, 409, "Permission already " + rec.Status
	}
	if decision == "terminal" && !isCodexSessionID(e.rec.SessionID) {
		s.mu.Unlock()
		return PermissionRecord{}, 400, "terminal handoff is only available for Codex permissions"
	}
	if decision == "allow-remember" && len(e.rec.Suggestions) == 0 {
		s.mu.Unlock()
		return PermissionRecord{}, 400, "Nothing to remember: the dialog offered no permission suggestions"
	}
	s.mu.Unlock()

	status := "allowed"
	if decision == "deny" {
		status = "denied"
	} else if decision == "terminal" {
		status = "resolved_elsewhere"
	}
	decidedBy := "office"
	if decision == "terminal" {
		decidedBy = "terminal"
	}
	rec, resolved := s.resolve(id, status, decidedBy, decision)
	if !resolved {
		s.mu.Lock()
		var cur PermissionRecord
		if e2, exists := s.records[id]; exists {
			cur = e2.rec
		}
		s.mu.Unlock()
		if cur.Status == "" {
			return PermissionRecord{}, 404, "Unknown permission"
		}
		return cur, 409, "Permission already " + cur.Status
	}
	return rec, 200, ""
}

func isCodexSessionID(sessionID string) bool {
	if strings.HasPrefix(sessionID, "codex:") {
		return true
	}
	_, rawSessionID, ok := strings.Cut(sessionID, "/")
	return ok && strings.HasPrefix(rawSessionID, "codex:")
}

// ResolveSession marks matching pending permissions for sessionID as resolved_elsewhere.
// If filter is nil, all pending permissions for sessionID are resolved.
func (s *Store) ResolveSession(sessionID, reason string, filter func(PermissionRecord) bool) int {
	s.mu.Lock()
	var ids []string
	for id, e := range s.records {
		if e.rec.SessionID != sessionID || e.rec.Status != "pending" {
			continue
		}
		if filter != nil && !filter(e.rec) {
			continue
		}
		ids = append(ids, id)
	}
	s.mu.Unlock()

	n := 0
	for _, id := range ids {
		if _, ok := s.resolve(id, "resolved_elsewhere", "terminal", ""); ok {
			n++
		}
	}
	return n
}

// MarkInteractive extends pending permissions for sessionID to DefaultWaitMaxMs.
func (s *Store) MarkInteractive(sessionID string) {
	nowMs := s.now().UnixMilli()
	var extended []PermissionRecord
	s.mu.Lock()
	for id, e := range s.records {
		if e.rec.SessionID != sessionID || e.rec.Status != "pending" {
			continue
		}
		newDeadline := e.rec.CreatedAt + DefaultWaitMaxMs
		if e.rec.Deadline >= newDeadline {
			continue
		}
		e.rec.Deadline = newDeadline
		if e.timer != nil {
			e.timer.Stop()
		}
		delay := newDeadline - nowMs
		if delay < 0 {
			delay = 0
		}
		pid := id
		e.timer = time.AfterFunc(time.Duration(delay)*time.Millisecond, func() {
			s.resolve(pid, "expired", "timeout", "")
		})
		extended = append(extended, e.rec)
	}
	s.mu.Unlock()

	if s.broadcast != nil {
		for _, rec := range extended {
			s.broadcast(map[string]any{
				"type":         "permission_extended",
				"permissionId": rec.ID,
				"sessionId":    rec.SessionID,
				"deadline":     rec.Deadline,
				"timestamp":    nowMs,
			})
		}
	}
}

func (s *Store) resolve(id, status, decidedBy, decision string) (PermissionRecord, bool) {
	nowMs := s.now().UnixMilli()
	s.mu.Lock()
	e, ok := s.records[id]
	if !ok || e.rec.Status != "pending" {
		s.mu.Unlock()
		return PermissionRecord{}, false
	}
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	e.rec.Status = status
	e.rec.DecidedBy = decidedBy
	if decision != "" {
		e.rec.Decision = decision
	}
	rec := e.rec
	waiters := e.waiters
	e.waiters = nil
	s.mu.Unlock()

	for _, ch := range waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}

	time.AfterFunc(ResolvedKeepMs*time.Millisecond, func() {
		s.mu.Lock()
		delete(s.records, id)
		s.mu.Unlock()
	})

	if s.broadcast != nil {
		s.broadcast(map[string]any{
			"type":         "permission_resolved",
			"permissionId": rec.ID,
			"sessionId":    rec.SessionID,
			"status":       rec.Status,
			"decidedBy":    rec.DecidedBy,
			"timestamp":    nowMs,
		})
	}
	return rec, true
}

// SendMacNotification displays a macOS notification via osascript (best-effort, non-blocking).
func SendMacNotification(title, body string) {
	if runtime.GOOS != "darwin" {
		return
	}
	esc := func(s string) string {
		s = strings.ReplaceAll(s, `\`, `\\`)
		return strings.ReplaceAll(s, `"`, `\"`)
	}
	script := fmt.Sprintf(`display notification "%s" with title "%s"`, esc(body), esc(title))
	_ = exec.Command("osascript", "-e", script).Start()
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
