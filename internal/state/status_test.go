package state

import (
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/statedb"
)

func newPersistentStatusStore(t *testing.T) (*StatusStore, *statedb.DB) {
	t.Helper()
	db, err := statedb.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := NewStatusStore(nil)
	if err := store.BindUsageDB(db); err != nil {
		t.Fatal(err)
	}
	return store, db
}

func TestAgentStatusEmptySnapshotClearsExistingAgents(t *testing.T) {
	store, _ := newPersistentStatusStore(t)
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

func TestUsageLimitWindowsSurvivePartialSessionReportsAndExpiry(t *testing.T) {
	store, _ := newPersistentStatusStore(t)
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	reset := float64(1796911800)
	store.Ingest(map[string]any{"type": "session_status", "sessionId": "claude:a", "rateLimits": map[string]any{"fiveHour": float64(6), "fiveHourResetsAt": reset, "sevenDay": float64(84)}})
	now = now.Add(time.Minute)
	store.Ingest(map[string]any{"type": "session_status", "sessionId": "claude:b", "rateLimits": map[string]any{"fiveHour": float64(8), "fiveHourResetsAt": reset, "sevenDay": float64(84)}})
	now = now.Add(time.Minute)
	event := store.Ingest(map[string]any{"type": "session_status", "sessionId": "claude:c", "rateLimits": map[string]any{"sevenDay": float64(82)}})
	merged, ok := event["usageLimit"].(*UsageLimit)
	if !ok || merged.FiveHour == nil || *merged.FiveHour != 8 || merged.SevenDay == nil || *merged.SevenDay != 84 {
		t.Fatalf("session event should broadcast the merged row: %#v", event)
	}
	now = now.Add(time.Minute)
	store.Ingest(map[string]any{"type": "session_status", "sessionId": "claude:d", "rateLimits": map[string]any{"sevenDay": float64(82)}})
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
	changedAt := time.Date(2026, 12, 10, 10, 1, 0, 0, time.UTC).UnixMilli()
	if row.FiveHour == nil || *row.FiveHour != 8 || row.SevenDay == nil || *row.SevenDay != 84 || row.FiveHourResetsAt == nil || *row.FiveHourResetsAt != reset || row.UpdatedAt != changedAt {
		t.Fatalf("partial/lower session reports should merge to 5h=8 and week=84: %#v", row)
	}
}

func TestUsageReportsAreIsolatedByOrigin(t *testing.T) {
	store, _ := newPersistentStatusStore(t)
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

func TestUsageLimitsPersistAcrossStatusStoreRestart(t *testing.T) {
	db, err := statedb.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first := NewStatusStore(nil)
	if err := first.BindUsageDB(db); err != nil {
		t.Fatal(err)
	}
	if _, err := first.IngestChecked(map[string]any{"type": "usage_report", "origin": "work", "agent": "claude", "family": "claude", "rateLimits": map[string]any{"fiveHour": float64(31), "fiveHourResetsAt": float64(2000)}}); err != nil {
		t.Fatal(err)
	}
	second := NewStatusStore(nil)
	if err := second.BindUsageDB(db); err != nil {
		t.Fatal(err)
	}
	rows := second.Summary().UsageLimits
	if len(rows) != 1 || rows[0].Origin != "work" || rows[0].FiveHour == nil || *rows[0].FiveHour != 31 || rows[0].FiveHourResetsAt == nil || *rows[0].FiveHourResetsAt != 2000 {
		t.Fatalf("usage limits did not reload: %+v", rows)
	}
}

func TestUsageReportWithoutStateDBFailsInsteadOfUsingMemory(t *testing.T) {
	store := NewStatusStore(nil)
	if _, err := store.IngestChecked(map[string]any{"type": "usage_report", "agent": "claude", "family": "claude", "rateLimits": map[string]any{"fiveHour": float64(30)}}); err == nil {
		t.Fatal("usage report without state DB unexpectedly succeeded")
	}
	if got := store.Summary().UsageLimits; len(got) != 0 {
		t.Fatalf("usage report fell back to memory: %+v", got)
	}
}

func TestRemoveUsageLimitsByOrigin(t *testing.T) {
	store, _ := newPersistentStatusStore(t)
	store.Ingest(map[string]any{"type": "usage_report", "origin": "work", "agent": "claude", "family": "claude", "rateLimits": map[string]any{"fiveHour": float64(10)}})
	store.Ingest(map[string]any{"type": "usage_report", "origin": "work", "agent": "codex", "family": "codex", "rateLimits": map[string]any{"fiveHour": float64(10)}})
	store.Ingest(map[string]any{"type": "usage_report", "agent": "claude", "family": "claude", "rateLimits": map[string]any{"fiveHour": float64(10)}})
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
	store, _ := newPersistentStatusStore(t)
	for _, row := range [][2]string{{"antigravity", "third-party"}, {"codex", "codex"}, {"antigravity", "gemini"}, {"claude", "claude"}} {
		store.Ingest(map[string]any{"type": "usage_report", "agent": row[0], "family": row[1], "rateLimits": map[string]any{"fiveHour": float64(10)}})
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

func TestUsageLimitMergeKeepsNewestMonotonicWindowValues(t *testing.T) {
	store, _ := newPersistentStatusStore(t)
	now := time.UnixMilli(10_000)
	store.now = func() time.Time { return now }
	report := func(limits map[string]any) map[string]any {
		t.Helper()
		event := store.Ingest(map[string]any{"type": "usage_report", "agent": "claude", "family": "claude", "rateLimits": limits})
		now = now.Add(time.Second)
		return event
	}

	report(map[string]any{"fiveHour": float64(6), "fiveHourResetsAt": float64(1000), "sevenDay": float64(84)})
	// Missing five-hour data and a lower no-reset weekly value leave both windows untouched.
	event := report(map[string]any{"sevenDay": float64(82)})
	row := store.Summary().UsageLimits[0]
	if *row.FiveHour != 6 || *row.SevenDay != 84 || row.UpdatedAt != 10_000 {
		t.Fatalf("missing/stale report should not replace window values or update timestamp: %#v", row)
	}

	// Same reset: the larger value wins and the event must contain the merged record.
	event = report(map[string]any{"fiveHour": float64(8), "fiveHourResetsAt": float64(1000)})
	merged := event["usageLimit"].(UsageLimit)
	if *merged.FiveHour != 8 || *merged.SevenDay != 84 || merged.UpdatedAt != 12_000 {
		t.Fatalf("event did not carry merged row: %#v", merged)
	}

	// A later reset begins a new window even when its usage is lower.
	report(map[string]any{"fiveHour": float64(5), "fiveHourResetsAt": float64(2000)})
	// An older reset, a lower value in the same window, or a missing reset cannot replace it.
	report(map[string]any{"fiveHour": float64(9), "fiveHourResetsAt": float64(1500)})
	report(map[string]any{"fiveHour": float64(99)})
	row = store.Summary().UsageLimits[0]
	if *row.FiveHour != 5 || *row.FiveHourResetsAt != 2000 || row.UpdatedAt != 13_000 {
		t.Fatalf("older or unknown reset overwrote newer window: %#v", row)
	}

	// A known reset supersedes a value with no reset; after that, no-reset reports cannot overwrite it.
	report(map[string]any{"sevenDay": float64(82), "sevenDayResetsAt": float64(3000)})
	report(map[string]any{"sevenDay": float64(99)})
	row = store.Summary().UsageLimits[0]
	if *row.SevenDay != 82 || *row.SevenDayResetsAt != 3000 {
		t.Fatalf("window with reset was replaced by report without reset: %#v", row)
	}
}

func TestMergeUsageWindowResetComparisonRules(t *testing.T) {
	ptr := func(v float64) *float64 { return &v }
	tests := []struct {
		name                string
		oldUsed, oldReset   *float64
		newUsed, newReset   *float64
		wantUsed, wantReset *float64
		wantChanged         bool
	}{
		{name: "same reset takes larger usage", oldUsed: ptr(6), oldReset: ptr(100), newUsed: ptr(8), newReset: ptr(100), wantUsed: ptr(8), wantReset: ptr(100), wantChanged: true},
		{name: "same reset keeps larger old usage", oldUsed: ptr(8), oldReset: ptr(100), newUsed: ptr(6), newReset: ptr(100), wantUsed: ptr(8), wantReset: ptr(100)},
		{name: "later reset starts a new window", oldUsed: ptr(80), oldReset: ptr(100), newUsed: ptr(5), newReset: ptr(200), wantUsed: ptr(5), wantReset: ptr(200), wantChanged: true},
		{name: "older reset is ignored", oldUsed: ptr(5), oldReset: ptr(200), newUsed: ptr(80), newReset: ptr(100), wantUsed: ptr(5), wantReset: ptr(200)},
		{name: "unknown reset cannot replace known reset", oldUsed: ptr(5), oldReset: ptr(200), newUsed: ptr(80), wantUsed: ptr(5), wantReset: ptr(200)},
		{name: "known reset replaces unknown reset", oldUsed: ptr(80), newUsed: ptr(5), newReset: ptr(200), wantUsed: ptr(5), wantReset: ptr(200), wantChanged: true},
		{name: "without resets larger usage wins", oldUsed: ptr(6), newUsed: ptr(8), wantUsed: ptr(8), wantChanged: true},
		{name: "without resets lower usage is ignored", oldUsed: ptr(8), newUsed: ptr(6), wantUsed: ptr(8)},
		{name: "missing usage leaves window unchanged", oldUsed: ptr(8), oldReset: ptr(100), newReset: ptr(200), wantUsed: ptr(8), wantReset: ptr(100)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			used, reset, changed := mergeUsageWindow(tt.oldUsed, tt.oldReset, tt.newUsed, tt.newReset)
			if !sameFloatPtr(used, tt.wantUsed) || !sameFloatPtr(reset, tt.wantReset) || changed != tt.wantChanged {
				t.Fatalf("merge = (%v, %v, %v), want (%v, %v, %v)", floatPtrValue(used), floatPtrValue(reset), changed, floatPtrValue(tt.wantUsed), floatPtrValue(tt.wantReset), tt.wantChanged)
			}
		})
	}
}

func sameFloatPtr(a, b *float64) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func floatPtrValue(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}
