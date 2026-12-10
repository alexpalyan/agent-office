package hook

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"time"
)

const codexRolloutTailBytes = 128 * 1024

// ReadCodexUsageTail reads only the end of a Codex rollout and returns its
// most recent token_count quota report.
func ReadCodexUsageTail(path string) map[string]any {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	start := info.Size() - codexRolloutTailBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil
	}
	if start > 0 {
		br := bufio.NewReader(f)
		if _, err := br.ReadString('\n'); err != nil {
			return nil
		}
		return ParseCodexUsageTail(br)
	}
	return ParseCodexUsageTail(f)
}

// ParseCodexUsageTail accepts a JSONL tail, ignoring a possibly partial first line.
func ParseCodexUsageTail(r io.Reader) map[string]any {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), 2*1024*1024)
	first, report := true, map[string]any(nil)
	for s.Scan() {
		line := bytes.TrimSpace(s.Bytes())
		if len(line) == 0 {
			continue
		}
		if first {
			first = false
			if line[0] != '{' {
				continue
			}
		}
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				Type       string                     `json:"type"`
				RateLimits map[string]json.RawMessage `json:"rate_limits"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &event) != nil || event.Type != "event_msg" || event.Payload.Type != "token_count" || len(event.Payload.RateLimits) == 0 {
			continue
		}
		limits := map[string]any{}
		for _, raw := range event.Payload.RateLimits {
			var win struct {
				UsedPercent   *float64 `json:"used_percent"`
				WindowMinutes int      `json:"window_minutes"`
				ResetsAt      *float64 `json:"resets_at"`
			}
			if json.Unmarshal(raw, &win) != nil || win.UsedPercent == nil || *win.UsedPercent < 0 || *win.UsedPercent > 100 {
				continue
			}
			switch win.WindowMinutes {
			case 300:
				limits["fiveHour"] = *win.UsedPercent
				if win.ResetsAt != nil {
					limits["fiveHourResetsAt"] = *win.ResetsAt
				}
			case 10080:
				limits["sevenDay"] = *win.UsedPercent
				if win.ResetsAt != nil {
					limits["sevenDayResetsAt"] = *win.ResetsAt
				}
			}
		}
		if len(limits) > 0 {
			if report == nil {
				report = make(map[string]any)
			}
			for k, v := range limits {
				report[k] = v
			}
		}
	}
	return report
}

// ParseAntigravityUsage parses the CLI statusLine quota event into normalized limits.
func ParseAntigravityUsage(raw []byte) map[string]map[string]any {
	return parseAntigravityUsageAt(raw, time.Now())
}

func parseAntigravityUsageAt(raw []byte, now time.Time) map[string]map[string]any {
	var event struct {
		Quota map[string]struct {
			RemainingCamel      *float64 `json:"remainingFraction"`
			RemainingSnake      *float64 `json:"remaining_fraction"`
			ResetTimeCamel      string   `json:"resetTime"`
			ResetTimeSnake      string   `json:"reset_time"`
			ResetInSecondsCamel *float64 `json:"resetInSeconds"`
			ResetInSecondsSnake *float64 `json:"reset_in_seconds"`
			Disabled            bool     `json:"disabled"`
		} `json:"quota"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return nil
	}
	out := map[string]map[string]any{}
	for id, q := range event.Quota {
		remaining := q.RemainingCamel
		if remaining == nil {
			remaining = q.RemainingSnake
		}
		if q.Disabled || remaining == nil || *remaining < 0 || *remaining > 1 {
			continue
		}
		key := id
		if len(key) == 0 {
			continue
		}
		family, window := antigravityQuotaParts(key)
		if family == "" || window == "" {
			continue
		}
		if out[family] == nil {
			out[family] = map[string]any{}
		}
		used := (1 - *remaining) * 100
		out[family][window] = used
		resetAt := int64(0)
		resetTime := q.ResetTimeCamel
		if resetTime == "" {
			resetTime = q.ResetTimeSnake
		}
		if resetTime != "" {
			if t, err := time.Parse(time.RFC3339Nano, resetTime); err == nil && t.Unix() > 0 {
				resetAt = t.Unix()
			}
		}
		resetInSeconds := q.ResetInSecondsCamel
		if resetInSeconds == nil {
			resetInSeconds = q.ResetInSecondsSnake
		}
		if resetAt == 0 && resetInSeconds != nil && *resetInSeconds > 0 {
			maxSeconds := float64(int64(^uint64(0)>>1)) / float64(time.Second)
			if *resetInSeconds <= maxSeconds {
				resetAt = now.Add(time.Duration(*resetInSeconds * float64(time.Second))).Unix()
			}
		}
		if resetAt > 0 {
			out[family][window+"ResetsAt"] = float64(resetAt)
		}
	}
	return out
}

func antigravityQuotaParts(id string) (family, window string) {
	lower := bytes.ToLower([]byte(id))
	s := string(lower)
	for _, suffix := range []string{"-five-hour", "-5-hour", "-5h", "-session"} {
		if len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix {
			window = "fiveHour"
			s = s[:len(s)-len(suffix)]
			break
		}
	}
	if window == "" && len(s) >= 7 && s[len(s)-7:] == "-weekly" {
		window = "sevenDay"
		s = s[:len(s)-7]
	}
	switch s {
	case "gemini":
		family = "gemini"
	case "3p", "third-party", "claude-gpt":
		family = "third-party"
	}
	return
}
