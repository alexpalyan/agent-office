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

func TestUsageReportsAreIsolatedByOrigin(t *testing.T) {
	store := NewStatusStore(nil)
	store.Ingest(map[string]any{"type": "usage_report", "agent": "claude", "family": "claude", "rateLimits": map[string]any{"fiveHour": float64(5)}})
	store.Ingest(map[string]any{"type": "usage_report", "agent": "codex", "family": "codex", "rateLimits": map[string]any{"fiveHour": float64(7)}})
	store.Ingest(map[string]any{"type": "usage_report", "origin": "work", "agent": "claude", "family": "claude", "rateLimits": map[string]any{"fiveHour": float64(10)}})
	store.Ingest(map[string]any{"type": "session_status", "origin": "home", "agent": "codex", "sessionId": "home/codex:session", "rateLimits": map[string]any{"fiveHour": float64(20)}})
	summary := store.Summary()
	if len(summary.UsageLimits) != 4 {
		t.Fatalf("expected local and three independent client rows: %#v", summary.UsageLimits)
	}
	if summary.UsageLimits[0].Origin != "" || *summary.UsageLimits[0].FiveHour != 5 || summary.UsageLimits[1].Origin != "" || *summary.UsageLimits[1].FiveHour != 7 || summary.UsageLimits[2].Origin != "home" || *summary.UsageLimits[2].FiveHour != 20 || summary.UsageLimits[3].Origin != "work" || *summary.UsageLimits[3].FiveHour != 10 {
		t.Fatalf("rows were not isolated and ordered: %#v", summary.UsageLimits)
	}
	if len(summary.Sessions) != 1 || summary.Sessions[0].RateLimits == nil || summary.Sessions[0].RateLimits.FiveHour == nil || *summary.Sessions[0].RateLimits.FiveHour != 20 {
		t.Fatalf("remote session should retain its own rate limits: %#v", summary.Sessions)
	}
}

func TestRemoveUsageLimitsByOrigin(t *testing.T) {
	store := NewStatusStore(nil)
	store.Ingest(map[string]any{"type": "usage_report", "origin": "work", "agent": "claude", "family": "claude"})
	store.Ingest(map[string]any{"type": "usage_report", "origin": "work", "agent": "codex", "family": "codex"})
	store.Ingest(map[string]any{"type": "usage_report", "agent": "claude", "family": "claude"})
	event := store.RemoveUsageLimitsByOrigin("work")
	if event == nil || event["type"] != "usage_limits_removed" || event["origin"] != "work" {
		t.Fatalf("missing removal broadcast event: %#v", event)
	}
	rows := store.Summary().UsageLimits
	if len(rows) != 1 || rows[0].Origin != "" {
		t.Fatalf("client rows remain after removal: %#v", rows)
	}
	if event := store.RemoveUsageLimitsByOrigin("work"); event != nil {
		t.Fatalf("unexpected duplicate removal event: %#v", event)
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
