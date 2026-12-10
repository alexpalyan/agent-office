package state

import (
	"testing"
	"time"
)

func TestAgentStatusEmptySnapshotClearsExistingAgents(t *testing.T) {
	store := NewStatusStore(nil)
	store.Ingest(map[string]any{
		"type":      "agent_status",
		"sessionId": "session-1",
		"agents": []any{map[string]any{
			"id": "agent-1", "tokens": float64(42),
		}},
	})
	store.Ingest(map[string]any{
		"type":      "agent_status",
		"sessionId": "session-1",
		"agents":    []any{},
	})

	summary := store.Summary()
	if len(summary.Sessions) != 1 {
		t.Fatalf("expected one session, got %d", len(summary.Sessions))
	}
	if agents := summary.Sessions[0].Agents; agents == nil || len(agents) != 0 {
		t.Fatalf("expected empty agent list after clearing snapshot, got %#v", agents)
	}
}

func TestUsageLimitsLatestReportSurvivesSessionExpiry(t *testing.T) {
	store := NewStatusStore(nil)
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	store.Ingest(map[string]any{"type": "session_status", "sessionId": "claude:one", "rateLimits": map[string]any{"fiveHour": float64(70), "sevenDay": float64(40)}})
	now = now.Add(time.Minute)
	store.Ingest(map[string]any{"type": "session_status", "sessionId": "claude:two", "rateLimits": map[string]any{"fiveHour": float64(20)}})
	now = now.Add(3 * time.Second)
	store.ExpireStale(time.Second)
	summary := store.Summary()
	if len(summary.Sessions) != 0 {
		t.Fatalf("expected sessions expired: %#v", summary.Sessions)
	}
	if len(summary.UsageLimits) != 1 {
		t.Fatalf("usage rows should remain: %#v", summary.UsageLimits)
	}
	row := summary.UsageLimits[0]
	if row.FiveHour == nil || *row.FiveHour != 20 || row.SevenDay != nil {
		t.Fatalf("latest report should replace previous family report: %#v", row)
	}
}

func TestRemoteUsageReportsDoNotChangeLocalUsageRows(t *testing.T) {
	store := NewStatusStore(nil)
	store.Ingest(map[string]any{"type": "usage_report", "origin": "remote-a", "agent": "claude", "family": "claude", "rateLimits": map[string]any{"fiveHour": float64(10)}})
	if got := store.Summary().UsageLimits; len(got) != 0 {
		t.Fatalf("remote usage report changed local rows: %#v", got)
	}
	store.Ingest(map[string]any{"type": "session_status", "origin": "remote-a", "sessionId": "remote-a/claude:session", "rateLimits": map[string]any{"fiveHour": float64(20)}})
	summary := store.Summary()
	if len(summary.UsageLimits) != 0 {
		t.Fatalf("remote session rate limits changed local rows: %#v", summary.UsageLimits)
	}
	if len(summary.Sessions) != 1 || summary.Sessions[0].RateLimits == nil || summary.Sessions[0].RateLimits.FiveHour == nil || *summary.Sessions[0].RateLimits.FiveHour != 20 {
		t.Fatalf("remote session should retain its own rate limits: %#v", summary.Sessions)
	}
}

func TestUsageReportValidationWhitelist(t *testing.T) {
	for _, valid := range [][2]string{{"claude", "claude"}, {"codex", "codex"}, {"antigravity", "gemini"}, {"antigravity", "third-party"}} {
		if msg := ValidateStatus(map[string]any{"type": "usage_report", "agent": valid[0], "family": valid[1]}); msg != "" {
			t.Errorf("valid report %v rejected: %s", valid, msg)
		}
	}
	for _, invalid := range [][2]string{{"unknown", "codex"}, {"claude", "gemini"}, {"antigravity", "other"}} {
		if msg := ValidateStatus(map[string]any{"type": "usage_report", "agent": invalid[0], "family": invalid[1]}); msg == "" {
			t.Errorf("invalid report %v accepted", invalid)
		}
	}
}

func TestUsageLimitSummaryOrder(t *testing.T) {
	store := NewStatusStore(nil)
	for _, row := range [][2]string{{"antigravity", "third-party"}, {"codex", "codex"}, {"antigravity", "gemini"}, {"claude", "claude"}} {
		store.Ingest(map[string]any{"type": "usage_report", "agent": row[0], "family": row[1]})
	}
	got := store.Summary().UsageLimits
	want := [][2]string{{"claude", "claude"}, {"codex", "codex"}, {"antigravity", "gemini"}, {"antigravity", "third-party"}}
	if len(got) != len(want) {
		t.Fatalf("got %d rows: %#v", len(got), got)
	}
	for i, row := range want {
		if got[i].Agent != row[0] || got[i].Family != row[1] {
			t.Fatalf("row %d = %s/%s, want %s/%s", i, got[i].Agent, got[i].Family, row[0], row[1])
		}
	}
}
