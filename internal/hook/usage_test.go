package hook

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexRolloutPathStaysInsideSessions(t *testing.T) {
	officeHome := t.TempDir()
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("CODEX_HOME", "")
	path := filepath.Join(userHome, ".codex", "sessions", "2026", "12", "rollout-abc.jsonl")
	if got := codexRolloutPath(officeHome, path); got != path {
		t.Fatalf("expected valid rollout path, got %q", got)
	}
	if got := codexRolloutPath(officeHome, filepath.Join(officeHome, ".codex", "sessions", "2026", "12", "rollout-office.jsonl")); got != "" {
		t.Fatalf("accepted rollout under office home instead of user home: %q", got)
	}
	if got := codexRolloutPath(officeHome, filepath.Join(userHome, "secret.jsonl")); got != "" {
		t.Fatalf("accepted path outside Codex sessions: %q", got)
	}
	if got := codexRolloutPath(officeHome, filepath.Join(userHome, ".codex", "sessions", "other.jsonl")); got != "" {
		t.Fatalf("accepted non-rollout file: %q", got)
	}
}

func TestParseAntigravityUsageSnakeCaseLiveEvent(t *testing.T) {
	input := `{"quota":{"3p-5h":{"remaining_fraction":1},"3p-weekly":{"remaining_fraction":1},"gemini-5h":{"remaining_fraction":0.9899333,"reset_time":"2026-12-10T12:05:16Z","reset_in_seconds":17816},"gemini-weekly":{"remaining_fraction":0.97294235,"reset_time":"2026-12-13T10:01:53Z","reset_in_seconds":269613}}}`
	now := time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC)
	got := parseAntigravityUsageAt([]byte(input), now)
	if math.Abs(got["gemini"]["fiveHour"].(float64)-1.00667) > 0.00001 || math.Abs(got["gemini"]["sevenDay"].(float64)-2.705765) > 0.00001 {
		t.Fatalf("unexpected Gemini usage: %#v", got["gemini"])
	}
	if got["gemini"]["fiveHourResetsAt"] != float64(time.Date(2026, 12, 10, 12, 5, 16, 0, time.UTC).Unix()) || got["gemini"]["sevenDayResetsAt"] != float64(time.Date(2026, 12, 13, 10, 1, 53, 0, time.UTC).Unix()) {
		t.Fatalf("unexpected Gemini resets: %#v", got["gemini"])
	}
	if got["third-party"]["fiveHour"] != float64(0) || got["third-party"]["sevenDay"] != float64(0) {
		t.Fatalf("unused third-party quotas should be accepted: %#v", got["third-party"])
	}
	if _, ok := got["third-party"]["fiveHourResetsAt"]; ok {
		t.Fatalf("reset is optional for 3P quotas: %#v", got["third-party"])
	}
}

func TestAntigravityResetInSecondsFallback(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ timeKey, secondsKey, resetTime string }{
		{"resetTime", "resetInSeconds", ""},
		{"resetTime", "resetInSeconds", "1970-01-01T00:00:00Z"},
		{"reset_time", "reset_in_seconds", ""},
		{"reset_time", "reset_in_seconds", "1970-01-01T00:00:00Z"},
	} {
		quota := map[string]any{"remainingFraction": 0.5, "remaining_fraction": 0.5, tc.secondsKey: 90.0}
		quota[tc.timeKey] = tc.resetTime
		input, err := json.Marshal(map[string]any{"quota": map[string]any{"gemini-5h": quota}})
		if err != nil {
			t.Fatal(err)
		}
		got := parseAntigravityUsageAt(input, now)
		if got["gemini"]["fiveHourResetsAt"] != float64(now.Add(90*time.Second).Unix()) {
			t.Fatalf("reset fallback for %s=%q: %#v", tc.timeKey, tc.resetTime, got)
		}
	}
}

func TestParseCodexUsageTailUsesWindowMinutes(t *testing.T) {
	input := `{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":55,"window_minutes":10080,"resets_at":1796888476},"secondary":{"used_percent":3,"window_minutes":300,"resets_at":1796894352},"other":{"used_percent":8,"window_minutes":60}}}}` + "\n"
	got := ParseCodexUsageTail(strings.NewReader(input))
	if got["fiveHour"] != float64(3) || got["sevenDay"] != float64(55) || got["fiveHourResetsAt"] != float64(1796894352) || got["sevenDayResetsAt"] != float64(1796888476) {
		t.Fatalf("unexpected limits: %#v", got)
	}
}

func TestParseCodexUsageTailToleratesMissingFieldsAndKeepsLatestReport(t *testing.T) {
	input := `{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":25,"window_minutes":300,"resets_at":100}}}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"secondary":{"used_percent":80,"window_minutes":10080}}}}` + "\n"
	got := ParseCodexUsageTail(strings.NewReader(input))
	if got["fiveHour"] != float64(25) || got["fiveHourResetsAt"] != float64(100) || got["sevenDay"] != float64(80) {
		t.Fatalf("unexpected latest limits: %#v", got)
	}
	if _, ok := got["sevenDayResetsAt"]; ok {
		t.Fatalf("missing reset should remain absent: %#v", got)
	}
}

func TestParseAntigravityUsage(t *testing.T) {
	input := `{"quota":{"gemini-five-hour":{"remainingFraction":0.75,"resetTime":"2030-01-02T03:04:05Z"},"gemini-weekly":{"remainingFraction":0.4,"resetTime":"1970-01-01T00:00:00Z"},"third-party-5h":{"remainingFraction":0.2},"claude-gpt-session":{"remainingFraction":0.9,"disabled":true},"unknown-monthly":{"remainingFraction":0.1}}}`
	got := ParseAntigravityUsage([]byte(input))
	if got["gemini"]["fiveHour"] != float64(25) || got["gemini"]["fiveHourResetsAt"] != float64(1893553445) {
		t.Fatalf("unexpected gemini quota: %#v", got["gemini"])
	}
	if got["gemini"]["sevenDay"] != float64(60) {
		t.Fatalf("missing weekly quota: %#v", got["gemini"])
	}
	if _, ok := got["gemini"]["sevenDayResetsAt"]; ok {
		t.Fatalf("epoch reset should be omitted: %#v", got["gemini"])
	}
	if got["third-party"]["fiveHour"] != float64(80) {
		t.Fatalf("missing third-party quota: %#v", got)
	}
	if _, ok := got["claude-gpt"]; ok {
		t.Fatalf("disabled quota must be skipped: %#v", got)
	}
}
