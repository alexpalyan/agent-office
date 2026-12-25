package state

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/alexpalyan/agent-office/internal/statedb"
)

const (
	StatusHistoryPoints = 60
	StatusBurnWindow    = 5 * time.Minute
	StatusMinBurnSpan   = 1 * time.Minute
	StatusMaxAgents     = 32
)

// StatusContext holds context window usage metrics.
type StatusContext struct {
	Used   float64 `json:"used"`
	Size   float64 `json:"size"`
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// StatusRateLimits holds rate limit usage percentages and reset timestamps.
type StatusRateLimits struct {
	FiveHour           *float64 `json:"fiveHour,omitempty"`
	FiveHourResetsAt   *float64 `json:"fiveHourResetsAt,omitempty"`
	SevenDay           *float64 `json:"sevenDay,omitempty"`
	SevenDayResetsAt   *float64 `json:"sevenDayResetsAt,omitempty"`
	SpendLimit         *float64 `json:"spendLimit,omitempty"`
	SpendLimitResetsAt *float64 `json:"spendLimitResetsAt,omitempty"`
}

// StatusAgent represents a subagent's live token/context status.
type StatusAgent struct {
	ID          string   `json:"id"`
	Tokens      float64  `json:"tokens"`
	ContextSize *float64 `json:"contextSize,omitempty"`
	Status      string   `json:"status,omitempty"`
	AgentType   string   `json:"agentType,omitempty"`
	Name        string   `json:"name,omitempty"`
	Model       string   `json:"model,omitempty"`
	Description string   `json:"description,omitempty"`
}

// StatusBurn holds per-minute burn rates.
type StatusBurn struct {
	DollarsPerMin float64 `json:"dollarsPerMin"`
	TokensPerMin  int64   `json:"tokensPerMin"`
}

// SessionStatus is the public status record for one session.
type SessionStatus struct {
	SessionID     string            `json:"sessionId"`
	Project       string            `json:"project,omitempty"`
	Model         string            `json:"model,omitempty"`
	ModelID       string            `json:"modelId,omitempty"`
	Source        string            `json:"source,omitempty"`
	Cost          float64           `json:"cost"`
	DurationMs    float64           `json:"durationMs"`
	APIDurationMs float64           `json:"apiDurationMs"`
	LinesAdded    float64           `json:"linesAdded"`
	LinesRemoved  float64           `json:"linesRemoved"`
	Context       *StatusContext    `json:"context,omitempty"`
	RateLimits    *StatusRateLimits `json:"rateLimits,omitempty"`
	Effort        string            `json:"effort,omitempty"`
	Exceeds200k   bool              `json:"exceeds200k,omitempty"`
	Version       string            `json:"version,omitempty"`
	Agents        []StatusAgent     `json:"agents,omitempty"`
	Burn          StatusBurn        `json:"burn"`
	UpdatedAt     int64             `json:"updatedAt"`
}

// StatusTotals holds aggregate metrics across all sessions.
type StatusTotals struct {
	CostToday     float64 `json:"costToday"`
	TokensPerMin  int64   `json:"tokensPerMin"`
	DollarsPerMin float64 `json:"dollarsPerMin"`
}

// StatusSummary mirrors GET /status and snapshot.statuses.
type StatusSummary struct {
	Sessions    []SessionStatus `json:"sessions"`
	Totals      StatusTotals    `json:"totals"`
	UsageLimits []UsageLimit    `json:"usageLimits,omitempty"`
}

// UsageLimit is the latest account-level quota report from one agent family.
type UsageLimit struct {
	Origin           string   `json:"origin,omitempty"`
	Agent            string   `json:"agent"`
	Family           string   `json:"family"`
	FiveHour         *float64 `json:"fiveHour,omitempty"`
	FiveHourResetsAt *float64 `json:"fiveHourResetsAt,omitempty"`
	SevenDay         *float64 `json:"sevenDay,omitempty"`
	SevenDayResetsAt *float64 `json:"sevenDayResetsAt,omitempty"`
	UpdatedAt        int64    `json:"updatedAt"`
}

type statusPoint struct {
	t      int64
	cost   float64
	tokens float64
}

type statusEntry struct {
	record  SessionStatus
	history []statusPoint
	carried float64
	day     string
}

// StatusStore tracks live cost, context, and burn-rate metrics per session.
type StatusStore struct {
	mu            sync.Mutex
	entries       map[string]*statusEntry
	usageLimits   map[string]UsageLimit
	usageDB       *statedb.DB
	retired       map[string]float64
	retiredDay    string
	now           func() time.Time
	onSessionCost func(sessionID string, cost float64)
}

// NewStatusStore creates a StatusStore.
func NewStatusStore(onSessionCost func(sessionID string, cost float64)) *StatusStore {
	return &StatusStore{
		entries:       make(map[string]*statusEntry),
		usageLimits:   make(map[string]UsageLimit),
		retired:       make(map[string]float64),
		now:           time.Now,
		onSessionCost: onSessionCost,
	}
}

// BindUsageDB loads durable quota rows and makes the database the only usage
// limit store. Call before the server begins accepting reports.
func (s *StatusStore) BindUsageDB(db *statedb.DB) error {
	if s == nil || db == nil {
		return errors.New("state store unavailable")
	}
	rows, err := db.ListAllUsageLimits()
	if err != nil {
		return fmt.Errorf("load usage limits: %w", err)
	}
	usage := make(map[string]UsageLimit, len(rows))
	for _, row := range rows {
		v := UsageLimit{Origin: row.Origin, Agent: row.Agent, Family: row.Family, FiveHour: row.FiveHour, FiveHourResetsAt: row.FiveHourResetsAt, SevenDay: row.SevenDay, SevenDayResetsAt: row.SevenDayResetsAt, UpdatedAt: row.UpdatedAt}
		usage[usageLimitKey(v)] = v
	}
	s.mu.Lock()
	s.usageDB = db
	s.usageLimits = usage
	s.mu.Unlock()
	return nil
}

// contextLimit uses the window size reported by the CLI for this session.
func (s *StatusStore) contextLimit(sessionID, model string) float64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.entries[sessionID]
	if entry == nil || entry.record.Context == nil {
		return 0
	}
	if id := entry.record.ModelID; id != "" && model != "" && id != model {
		return 0
	}
	return entry.record.Context.Size
}

// ValidateStatus checks a POST /status payload, returning an error string or "".
func ValidateStatus(body map[string]any) string {
	if body == nil {
		return "Missing body"
	}
	typ, _ := body["type"].(string)
	if typ == "" {
		return "Missing event type"
	}
	if typ == "usage_report" {
		agent, _ := body["agent"].(string)
		family, _ := body["family"].(string)
		valid := (agent == "claude" && family == "claude") || (agent == "codex" && family == "codex") || (agent == "antigravity" && (family == "gemini" || family == "third-party"))
		if !valid {
			return "Invalid usage agent or family"
		}
		return ""
	}
	if typ != "session_status" && typ != "agent_status" {
		return "Unknown status type: " + typ
	}
	sid, _ := body["sessionId"].(string)
	if sid == "" {
		return "Missing sessionId"
	}
	if typ == "agent_status" {
		if _, ok := body["agents"].([]any); !ok {
			return "Missing agents"
		}
	}
	return ""
}

// Ingest applies a validated POST /status payload and returns the WS broadcast event.
func (s *StatusStore) Ingest(body map[string]any) map[string]any {
	event, _ := s.IngestChecked(body)
	return event
}

func (s *StatusStore) IngestChecked(body map[string]any) (map[string]any, error) {
	now := s.now()
	nowMs := now.UnixMilli()
	today := LocalDate(now)

	typ, _ := body["type"].(string)
	if typ == "usage_report" {
		return s.ingestUsage(body, nowMs)
	}
	sid, _ := body["sessionId"].(string)

	s.mu.Lock()
	if s.retiredDay != today {
		s.retiredDay = today
		s.retired = make(map[string]float64)
	}
	entry := s.entries[sid]
	var usageLimit *UsageLimit
	var usageErr error
	if entry == nil {
		carried := s.retired[sid]
		delete(s.retired, sid)
		entry = &statusEntry{
			record:  SessionStatus{SessionID: sid},
			carried: carried,
			day:     today,
		}
		s.entries[sid] = entry
	}
	if entry.day != today {
		entry.day = today
		entry.carried = 0
	}

	if typ == "session_status" {
		entry.record.Source = "statusline"
		if v := clampStr(body["project"], 200); v != "" {
			entry.record.Project = v
		}
		if v := clampStr(body["model"], 200); v != "" {
			entry.record.Model = v
		}
		if v := clampStr(body["modelId"], 200); v != "" {
			entry.record.ModelID = v
		}
		if v := clampStr(body["effort"], 40); v != "" {
			entry.record.Effort = v
		}
		if v := clampStr(body["version"], 80); v != "" {
			entry.record.Version = v
		}
		if ex, ok := body["exceeds200k"].(bool); ok {
			entry.record.Exceeds200k = ex
		}
		if cost, ok := toFloat(body["cost"]); ok && cost >= 0 {
			entry.record.Cost = cost
		}
		if d, ok := toFloat(body["durationMs"]); ok && d >= 0 {
			entry.record.DurationMs = d
		}
		if d, ok := toFloat(body["apiDurationMs"]); ok && d >= 0 {
			entry.record.APIDurationMs = d
		}
		if la, ok := toFloat(body["linesAdded"]); ok && la >= 0 {
			entry.record.LinesAdded = la
		}
		if lr, ok := toFloat(body["linesRemoved"]); ok && lr >= 0 {
			entry.record.LinesRemoved = lr
		}
		var turnTokens float64
		if ctxMap, ok := body["context"].(map[string]any); ok {
			ctx := &StatusContext{}
			ctx.Used, _ = toFloat(ctxMap["used"])
			ctx.Size, _ = toFloat(ctxMap["size"])
			ctx.Input, _ = toFloat(ctxMap["input"])
			ctx.Output, _ = toFloat(ctxMap["output"])
			entry.record.Context = ctx
			turnTokens = math.Max(0, ctx.Input) + math.Max(0, ctx.Output)
		}
		if rlMap, ok := body["rateLimits"].(map[string]any); ok {
			entry.record.RateLimits = sanitiseRateLimits(rlMap)
			if entry.record.RateLimits != nil {
				agent := clampStr(body["agent"], 40)
				if agent == "" {
					agent = "claude"
				}
				if usageAgentFamilyAllowed(agent, agent) {
					v := UsageLimit{Origin: clampStr(body["origin"], 200), Agent: agent, Family: agent, FiveHour: entry.record.RateLimits.FiveHour, FiveHourResetsAt: entry.record.RateLimits.FiveHourResetsAt, SevenDay: entry.record.RateLimits.SevenDay, SevenDayResetsAt: entry.record.RateLimits.SevenDayResetsAt, UpdatedAt: nowMs}
					if merged, ok, err := s.updateUsageLocked(v); err != nil {
						usageErr = err
					} else if ok {
						usageLimit = &merged
					}
				}
			}
		}
		entry.history = append(entry.history, statusPoint{
			t:      nowMs,
			cost:   entry.record.Cost,
			tokens: turnTokens,
		})
		if len(entry.history) > StatusHistoryPoints {
			entry.history = entry.history[len(entry.history)-StatusHistoryPoints:]
		}
		entry.record.Burn = computeBurn(entry.history, nowMs)
	} else if typ == "agent_status" {
		if rawAgents, ok := body["agents"].([]any); ok {
			entry.record.Agents = sanitiseStatusAgents(rawAgents)
		}
	}

	entry.record.UpdatedAt = nowMs
	recCopy := entry.record
	totals := s.totalsLocked(today, nowMs)
	s.mu.Unlock()
	if usageErr != nil {
		return nil, usageErr
	}

	if typ == "session_status" && s.onSessionCost != nil {
		s.onSessionCost(sid, recCopy.Cost)
	}

	if typ == "agent_status" {
		return map[string]any{
			"type":      "agent_status",
			"sessionId": sid,
			"agents":    recCopy.Agents,
			"timestamp": nowMs,
		}, nil
	}
	event := map[string]any{
		"type":      "session_status",
		"sessionId": sid,
		"session":   recCopy,
		"totals":    totals,
		"timestamp": nowMs,
	}
	if usageLimit != nil {
		event["usageLimit"] = usageLimit
	}
	return event, nil
}

func (s *StatusStore) ingestUsage(body map[string]any, nowMs int64) (map[string]any, error) {
	limits := UsageLimit{Origin: clampStr(body["origin"], 200), Agent: clampStr(body["agent"], 40), Family: clampStr(body["family"], 40), UpdatedAt: nowMs}
	if raw, ok := body["rateLimits"].(map[string]any); ok {
		rl := sanitiseRateLimits(raw)
		if rl != nil {
			limits.FiveHour, limits.FiveHourResetsAt, limits.SevenDay, limits.SevenDayResetsAt = rl.FiveHour, rl.FiveHourResetsAt, rl.SevenDay, rl.SevenDayResetsAt
		}
	}
	s.mu.Lock()
	merged, ok, err := s.updateUsageLocked(limits)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return map[string]any{"type": "usage_report", "usageLimit": merged, "timestamp": nowMs}, nil
}

func (s *StatusStore) updateUsageLocked(v UsageLimit) (UsageLimit, bool, error) {
	if v.Agent == "" || v.Family == "" {
		return UsageLimit{}, false, nil
	}
	key := usageLimitKey(v)
	old, exists := s.usageLimits[key]
	if !exists {
		if !hasUsageWindow(v) {
			return UsageLimit{}, false, nil
		}
		if s.usageDB == nil {
			return UsageLimit{}, false, errors.New("state store unavailable")
		}
		if err := s.usageDB.PutUsageLimit(toStateDBUsageLimit(v)); err != nil {
			return UsageLimit{}, false, err
		}
		if s.usageLimits == nil {
			s.usageLimits = make(map[string]UsageLimit)
		}
		s.usageLimits[key] = v
		return v, true, nil
	}

	merged := old
	if s.usageDB == nil {
		return UsageLimit{}, false, errors.New("state store unavailable")
	}
	var changed bool
	merged.FiveHour, merged.FiveHourResetsAt, changed = mergeUsageWindow(old.FiveHour, old.FiveHourResetsAt, v.FiveHour, v.FiveHourResetsAt)
	anyChanged := changed
	merged.SevenDay, merged.SevenDayResetsAt, changed = mergeUsageWindow(old.SevenDay, old.SevenDayResetsAt, v.SevenDay, v.SevenDayResetsAt)
	anyChanged = anyChanged || changed
	if anyChanged {
		merged.UpdatedAt = v.UpdatedAt
		if err := s.usageDB.PutUsageLimit(toStateDBUsageLimit(merged)); err != nil {
			return UsageLimit{}, false, err
		}
		s.usageLimits[key] = merged
	}
	return merged, true, nil
}

func usageLimitKey(v UsageLimit) string { return v.Origin + "\x00" + v.Agent + "\x00" + v.Family }

func toStateDBUsageLimit(v UsageLimit) statedb.UsageLimit {
	return statedb.UsageLimit{Origin: v.Origin, Agent: v.Agent, Family: v.Family, FiveHour: v.FiveHour, FiveHourResetsAt: v.FiveHourResetsAt, SevenDay: v.SevenDay, SevenDayResetsAt: v.SevenDayResetsAt, UpdatedAt: v.UpdatedAt}
}

func hasUsageWindow(v UsageLimit) bool {
	return v.FiveHour != nil || v.SevenDay != nil
}

// mergeUsageWindow keeps monotonic usage within one reset window. A later
// reset timestamp starts a new window; without reset timestamps, percentages
// are compared only to other reports that also lack one.
func mergeUsageWindow(oldUsed, oldReset, newUsed, newReset *float64) (*float64, *float64, bool) {
	if newUsed == nil {
		return oldUsed, oldReset, false
	}
	if oldUsed == nil {
		return newUsed, newReset, true
	}
	switch {
	case oldReset != nil && newReset == nil:
		return oldUsed, oldReset, false
	case oldReset == nil && newReset != nil:
		return newUsed, newReset, true
	case oldReset != nil && newReset != nil:
		if *newReset > *oldReset || (*newReset == *oldReset && *newUsed > *oldUsed) {
			return newUsed, newReset, true
		}
	default:
		if *newUsed > *oldUsed {
			return newUsed, nil, true
		}
	}
	return oldUsed, oldReset, false
}

// Summary returns the current StatusSummary across all tracked sessions.
func (s *StatusStore) Summary() StatusSummary {
	now := s.now()
	nowMs := now.UnixMilli()
	today := LocalDate(now)

	s.mu.Lock()
	defer s.mu.Unlock()

	sessions := make([]SessionStatus, 0, len(s.entries))
	for _, e := range s.entries {
		e.record.Burn = computeBurn(e.history, nowMs)
		sessions = append(sessions, e.record)
	}
	usage := make([]UsageLimit, 0, len(s.usageLimits))
	for _, v := range s.usageLimits {
		usage = append(usage, v)
	}
	sort.Slice(usage, func(i, j int) bool {
		if usage[i].Origin == "" && usage[j].Origin != "" {
			return true
		}
		if usage[j].Origin == "" && usage[i].Origin != "" {
			return false
		}
		if usage[i].Origin != usage[j].Origin {
			return usage[i].Origin < usage[j].Origin
		}
		return usageLimitOrder(usage[i]) < usageLimitOrder(usage[j])
	})
	return StatusSummary{
		Sessions:    sessions,
		Totals:      s.totalsLocked(today, nowMs),
		UsageLimits: usage,
	}
}

func usageAgentFamilyAllowed(agent, family string) bool {
	return (agent == "claude" && family == "claude") || (agent == "codex" && family == "codex") || (agent == "antigravity" && (family == "gemini" || family == "third-party"))
}

// RemoveUsageLimitsByOrigin removes every quota row owned by a revoked client.
func (s *StatusStore) RemoveUsageLimitsByOrigin(origin string) map[string]any {
	event, _ := s.RemoveUsageLimitsByOriginChecked(origin)
	return event
}

func (s *StatusStore) RemoveUsageLimitsByOriginChecked(origin string) (map[string]any, error) {
	if s == nil || origin == "" {
		return nil, nil
	}
	s.mu.Lock()
	if s.usageDB == nil {
		s.mu.Unlock()
		return nil, errors.New("state store unavailable")
	}
	if err := s.usageDB.DeleteUsageLimits(origin); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	removed := false
	for key, row := range s.usageLimits {
		if row.Origin == origin {
			delete(s.usageLimits, key)
			removed = true
		}
	}
	s.mu.Unlock()
	if !removed {
		return nil, nil
	}
	return map[string]any{"type": "usage_limits_removed", "origin": origin, "timestamp": s.now().UnixMilli()}, nil
}

func usageLimitOrder(v UsageLimit) int {
	switch v.Agent {
	case "claude":
		return 0
	case "codex":
		return 1
	case "antigravity":
		if v.Family == "gemini" {
			return 2
		}
		if v.Family == "third-party" {
			return 3
		}
	}
	return 100
}

// ExpireStale removes status entries older than staleAfter, banking today's cost in retired.
func (s *StatusStore) ExpireStale(staleAfter time.Duration) {
	now := s.now()
	cutoff := now.UnixMilli() - staleAfter.Milliseconds()
	today := LocalDate(now)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retiredDay != today {
		s.retiredDay = today
		s.retired = make(map[string]float64)
	}
	for sid, e := range s.entries {
		if e.record.UpdatedAt < cutoff {
			if e.day == today {
				banked := math.Max(e.record.Cost, e.carried)
				if banked > 0 {
					s.retired[sid] = banked
				}
			}
			delete(s.entries, sid)
		}
	}
}

func (s *StatusStore) totalsLocked(today string, nowMs int64) StatusTotals {
	var costToday, dpm float64
	var tpm int64
	if s.retiredDay == today {
		for _, v := range s.retired {
			costToday += v
		}
	}
	for _, e := range s.entries {
		if e.day == today {
			costToday += math.Max(e.record.Cost, e.carried)
		}
		b := computeBurn(e.history, nowMs)
		dpm += b.DollarsPerMin
		tpm += b.TokensPerMin
	}
	return StatusTotals{
		CostToday:     math.Round(costToday*1e6) / 1e6,
		TokensPerMin:  tpm,
		DollarsPerMin: math.Round(dpm*1e6) / 1e6,
	}
}

func computeBurn(history []statusPoint, nowMs int64) StatusBurn {
	cutoff := nowMs - StatusBurnWindow.Milliseconds()
	var win []statusPoint
	for _, p := range history {
		if p.t >= cutoff && p.t <= nowMs {
			win = append(win, p)
		}
	}
	if len(win) < 2 {
		return StatusBurn{}
	}
	oldest := win[0]
	latest := win[len(win)-1]
	spanMs := nowMs - oldest.t
	if spanMs < StatusMinBurnSpan.Milliseconds() {
		spanMs = StatusMinBurnSpan.Milliseconds()
	}
	if spanMs > StatusBurnWindow.Milliseconds() {
		spanMs = StatusBurnWindow.Milliseconds()
	}
	spanMin := float64(spanMs) / 60_000.0
	dollars := math.Max(0, latest.cost-oldest.cost) / spanMin
	var tokens float64
	for _, p := range win[1:] {
		tokens += p.tokens
	}
	return StatusBurn{
		DollarsPerMin: math.Round(dollars*1e6) / 1e6,
		TokensPerMin:  int64(math.Round(tokens / spanMin)),
	}
}

func sanitiseRateLimits(raw map[string]any) *StatusRateLimits {
	rl := &StatusRateLimits{}
	hasAny := false
	if v, ok := toFloat(raw["fiveHour"]); ok && v >= 0 && v <= 999 {
		rl.FiveHour = &v
		hasAny = true
	}
	if v, ok := toFloat(raw["fiveHourResetsAt"]); ok && v >= 0 {
		rl.FiveHourResetsAt = &v
		hasAny = true
	}
	if v, ok := toFloat(raw["sevenDay"]); ok && v >= 0 && v <= 999 {
		rl.SevenDay = &v
		hasAny = true
	}
	if v, ok := toFloat(raw["sevenDayResetsAt"]); ok && v >= 0 {
		rl.SevenDayResetsAt = &v
		hasAny = true
	}
	if v, ok := toFloat(raw["spendLimit"]); ok && v >= 0 && v <= 999 {
		rl.SpendLimit = &v
		hasAny = true
	}
	if v, ok := toFloat(raw["spendLimitResetsAt"]); ok && v >= 0 {
		rl.SpendLimitResetsAt = &v
		hasAny = true
	}
	if !hasAny {
		return nil
	}
	return rl
}

func sanitiseStatusAgents(raw []any) []StatusAgent {
	out := make([]StatusAgent, 0, len(raw))
	for _, item := range raw {
		if len(out) >= StatusMaxAgents {
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := clampStr(m["id"], 200)
		if id == "" {
			continue
		}
		toks, _ := toFloat(m["tokens"])
		if toks < 0 {
			toks = 0
		}
		ag := StatusAgent{
			ID:          id,
			Tokens:      toks,
			Status:      clampStr(m["status"], 200),
			AgentType:   clampStr(m["agentType"], 200),
			Name:        clampStr(m["name"], 200),
			Model:       clampStr(m["model"], 200),
			Description: clampStr(m["description"], 200),
		}
		if cs, ok := toFloat(m["contextSize"]); ok && cs > 0 {
			ag.ContextSize = &cs
		}
		out = append(out, ag)
	}
	return out
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}
