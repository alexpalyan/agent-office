package state

import (
	"sync"
	"time"
)

const (
	MaxSignalsPerEvent = 8
	SignalRingSize     = 100
	SnapshotSignals    = 20
)

// SignalKinds lists all recognized signal types from hooks and POST /signal.
var SignalKinds = map[string]bool{
	"deploy_start":   true,
	"deploy_success": true,
	"deploy_fail":    true,
	"build_start":    true,
	"build_ok":       true,
	"build_failed":   true,
	"test_start":     true,
	"test_ok":        true,
	"test_failed":    true,
	"push":           true,
	"push_done":      true,
	"push_failed":    true,
}

// SignalInput is the sanitized signal payload from a hook or POST /signal.
type SignalInput struct {
	Kind        string `json:"kind"`
	Target      string `json:"target,omitempty"`
	Command     string `json:"command,omitempty"`
	Error       string `json:"error,omitempty"`
	Detail      string `json:"detail,omitempty"`
	Branch      string `json:"branch,omitempty"`
	ExitCode    *int   `json:"exitCode,omitempty"`
	ToDefault   *bool  `json:"toDefault,omitempty"`
	Interrupted bool   `json:"interrupted,omitempty"`
}

// SignalRecord is a stored signal in the ring buffer.
type SignalRecord struct {
	Kind        string `json:"kind"`
	Target      string `json:"target,omitempty"`
	Command     string `json:"command,omitempty"`
	Error       string `json:"error,omitempty"`
	Detail      string `json:"detail,omitempty"`
	Branch      string `json:"branch,omitempty"`
	ExitCode    *int   `json:"exitCode,omitempty"`
	ToDefault   *bool  `json:"toDefault,omitempty"`
	Interrupted bool   `json:"interrupted,omitempty"`
	SessionID   string `json:"sessionId,omitempty"`
	Project     string `json:"project,omitempty"`
	AgentID     string `json:"agentId,omitempty"`
	AgentName   string `json:"agentName,omitempty"`
	At          int64  `json:"at"`
	Seq         int64  `json:"seq"`
}

// PublicSignal strips the raw command string (for trusted UI / WS snapshot).
func PublicSignal(r SignalRecord) SignalRecord {
	r.Command = ""
	return r
}

// ReadOnlySignal strips command, error, and detail (for unauthenticated GET /signals and read-only WS).
func ReadOnlySignal(r SignalRecord) SignalRecord {
	r.Command = ""
	r.Error = ""
	r.Detail = ""
	return r
}

// SanitiseSignals validates and clamps an incoming list of raw signal maps.
func SanitiseSignals(raw []map[string]any) []SignalInput {
	if len(raw) == 0 {
		return nil
	}
	var out []SignalInput
	for _, s := range raw {
		if s == nil {
			continue
		}
		kind, _ := s["kind"].(string)
		if !SignalKinds[kind] {
			continue
		}
		item := SignalInput{
			Kind:    kind,
			Target:  clampStr(s["target"], 80),
			Command: clampStr(s["command"], 160),
			Error:   clampStr(s["error"], 200),
			Detail:  clampStr(s["detail"], 120),
			Branch:  clampStr(s["branch"], 120),
		}
		if ec, ok := toInt(s["exitCode"]); ok && ec >= 0 && ec <= 255 {
			item.ExitCode = &ec
		}
		if td, ok := s["toDefault"].(bool); ok {
			item.ToDefault = &td
		}
		if intr, ok := s["interrupted"].(bool); ok && intr {
			item.Interrupted = true
		}
		out = append(out, item)
	}
	return out
}

// SignalStore keeps the global and per-session signal rings.
type SignalStore struct {
	mu     sync.Mutex
	ring   []SignalRecord
	bySess map[string][]SignalRecord
	seq    int64
}

// NewSignalStore creates a SignalStore.
func NewSignalStore() *SignalStore {
	return &SignalStore{
		bySess: make(map[string][]SignalRecord),
	}
}

// Record appends a signal to the global and optional per-session ring, returning the stored record.
func (s *SignalStore) Record(sig SignalInput, sessionID, project, agentID, agentName string) SignalRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seq++
	rec := SignalRecord{
		Kind:        sig.Kind,
		Target:      sig.Target,
		Command:     sig.Command,
		Error:       sig.Error,
		Detail:      sig.Detail,
		Branch:      sig.Branch,
		ExitCode:    sig.ExitCode,
		ToDefault:   sig.ToDefault,
		Interrupted: sig.Interrupted,
		SessionID:   sessionID,
		Project:     project,
		AgentID:     agentID,
		AgentName:   agentName,
		At:          time.Now().UnixMilli(),
		Seq:         s.seq,
	}
	s.ring = appendRing(s.ring, rec)
	if sessionID != "" {
		s.bySess[sessionID] = appendRing(s.bySess[sessionID], rec)
	}
	return rec
}

// Snapshot returns up to the last SnapshotSignals public records.
func (s *SignalStore) Snapshot(trusted bool) []SignalRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	start := 0
	if len(s.ring) > SnapshotSignals {
		start = len(s.ring) - SnapshotSignals
	}
	out := make([]SignalRecord, 0, len(s.ring)-start)
	for _, r := range s.ring[start:] {
		if trusted {
			out = append(out, PublicSignal(r))
		} else {
			out = append(out, ReadOnlySignal(r))
		}
	}
	return out
}

// List returns signals after sinceMs (if > 0), optionally filtered by sessionID.
func (s *SignalStore) List(sinceMs int64, sessionID string, withCommand bool) []SignalRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	src := s.ring
	if sessionID != "" {
		src = s.bySess[sessionID]
	}
	out := make([]SignalRecord, 0, len(src))
	for _, r := range src {
		if sinceMs > 0 && r.At <= sinceMs {
			continue
		}
		if withCommand {
			out = append(out, r)
		} else {
			out = append(out, ReadOnlySignal(r))
		}
	}
	return out
}

// DeleteSession drops the per-session signal ring when a session is forgotten.
func (s *SignalStore) DeleteSession(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bySess, sessionID)
}

func appendRing(ring []SignalRecord, rec SignalRecord) []SignalRecord {
	ring = append(ring, rec)
	if len(ring) > SignalRingSize {
		ring = ring[len(ring)-SignalRingSize:]
	}
	return ring
}

func clampStr(v any, maxLen int) string {
	s, ok := v.(string)
	if !ok || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) > maxLen {
		return string(runes[:maxLen])
	}
	return s
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n == float64(int(n)) {
			return int(n), true
		}
	}
	return 0, false
}
