package state

import (
	"os"
	"runtime"
	"testing"
)

func TestPIDFallbackKill0AndStartTime(t *testing.T) {
	pid := os.Getpid()
	if !ProcessAlive(pid) {
		t.Fatalf("expected current process %d to be alive", pid)
	}
	if ProcessAlive(9999999) {
		t.Fatalf("expected bogus PID to be dead")
	}

	if runtime.GOOS == "darwin" {
		startMs, ok := ProcessStartTimeMs(pid)
		if !ok || startMs <= 0 {
			t.Fatalf("ProcessStartTimeMs(%d) = (%d, %v), want > 0, true", pid, startMs, ok)
		}
		if !ProcessMatches(pid, startMs) {
			t.Fatalf("ProcessMatches(%d, %d) = false, want true", pid, startMs)
		}
		// Mismatched start time (PID reuse protection) must return false.
		if ProcessMatches(pid, startMs-60_000) {
			t.Fatalf("expected PID reuse mismatch to return false")
		}
	}

	o := NewOffice(120, nil, nil, nil)
	startMs, _ := ProcessStartTimeMs(pid)
	// Main-user session even with dead PID must NEVER be closed via PID fallback.
	o.IngestEvent(map[string]any{"type": "session_started", "sessionId": "main-dead", "pid": 9999999, "pidStartMs": int64(1000)})
	// Client session whose companion IS online must NOT be checked via PID.
	o.IngestEvent(map[string]any{"type": "session_started", "origin": "work", "sessionId": "work/online-dead", "pid": 9999999, "pidStartMs": int64(1000)})
	// Client session whose companion is offline MUST be closed via PID fallback.
	o.IngestEvent(map[string]any{"type": "session_started", "origin": "offlinecli", "sessionId": "offlinecli/dead-1", "pid": 9999999, "pidStartMs": int64(1000)})
	// Client session with live current PID stays active.
	o.IngestEvent(map[string]any{"type": "session_started", "origin": "offlinecli", "sessionId": "offlinecli/live-1", "pid": pid, "pidStartMs": startMs})

	o.SweepDeadPIDs(func(origin string) bool { return origin == "work" }, nil)

	for _, s := range o.SessionsList(false) {
		switch s.ID {
		case "main-dead":
			if s.State != "active" {
				t.Fatalf("main-user session must never be ended by PID, got state=%s", s.State)
			}
		case "work/online-dead":
			if s.State != "active" {
				t.Fatalf("client session with online companion must not be ended by PID, got state=%s", s.State)
			}
		case "offlinecli/dead-1":
			if s.State != "ended" {
				t.Fatalf("offline client session with dead PID must be ended, got state=%s", s.State)
			}
		case "offlinecli/live-1":
			if s.State != "active" {
				t.Fatalf("offline client session with live PID must stay active, got state=%s", s.State)
			}
		}
	}
}
