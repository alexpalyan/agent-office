package state

import (
	"sync"
	"time"
)

const HealthThrottle = 5 * time.Second

// HealthSnapshot mirrors GET /health.
type HealthSnapshot struct {
	Status      string `json:"status"`
	Agents      int    `json:"agents"`
	Clients     int    `json:"clients"`
	Sessions    int    `json:"sessions"`
	LastHookAt  *int64 `json:"lastHookAt"`
	HooksSeen   int64  `json:"hooksSeen"`
	UIAvailable bool   `json:"uiAvailable"`
	Version     string `json:"version"`
	UptimeMs    int64  `json:"uptimeMs"`
	Proof       string `json:"proof,omitempty"`
}

// HealthCounts supplies live counts for the health snapshot.
type HealthCounts func() (agents, clients, sessions int)

// Health tracks pipeline health and throttles health WebSocket broadcasts.
type Health struct {
	mu          sync.Mutex
	bootAt      time.Time
	uiAvailable bool
	version     string
	counts      HealthCounts
	broadcast   func(any)
	throttle    time.Duration

	hooksSeen       int64
	lastHookAt      *int64
	lastBroadcastAt time.Time
	timer           *time.Timer
}

// NewHealth creates a Health tracker.
func NewHealth(version string, uiAvailable bool, counts HealthCounts, broadcast func(any)) *Health {
	return &Health{
		bootAt:      time.Now(),
		uiAvailable: uiAvailable,
		version:     version,
		counts:      counts,
		broadcast:   broadcast,
		throttle:    HealthThrottle,
	}
}

// Snapshot returns the current HealthSnapshot.
func (h *Health) Snapshot() HealthSnapshot {
	var agents, clients, sessions int
	if h.counts != nil {
		agents, clients, sessions = h.counts()
	}

	h.mu.Lock()
	hooksSeen := h.hooksSeen
	var lastHook *int64
	if h.lastHookAt != nil {
		v := *h.lastHookAt
		lastHook = &v
	}
	uptime := time.Since(h.bootAt).Milliseconds()
	h.mu.Unlock()

	if uptime < 0 {
		uptime = 0
	}
	return HealthSnapshot{
		Status:      "ok",
		Agents:      agents,
		Clients:     clients,
		Sessions:    sessions,
		LastHookAt:  lastHook,
		HooksSeen:   hooksSeen,
		UIAvailable: h.uiAvailable,
		Version:     h.version,
		UptimeMs:    uptime,
	}
}

// Event returns the WebSocket broadcast payload for health.
func (h *Health) Event() map[string]any {
	return map[string]any{
		"type":      "health",
		"health":    h.Snapshot(),
		"timestamp": time.Now().UnixMilli(),
	}
}

// MarkHook records a validated hook event and schedules a throttled health broadcast.
func (h *Health) MarkHook() {
	now := time.Now()
	nowMs := now.UnixMilli()

	h.mu.Lock()
	h.hooksSeen++
	h.lastHookAt = &nowMs
	if h.timer != nil {
		h.mu.Unlock()
		return
	}
	elapsed := now.Sub(h.lastBroadcastAt)
	if h.lastBroadcastAt.IsZero() || elapsed >= h.throttle {
		h.lastBroadcastAt = now
		h.mu.Unlock()
		if h.broadcast != nil {
			h.broadcast(h.Event())
		}
		return
	}
	wait := h.throttle - elapsed
	h.timer = time.AfterFunc(wait, func() {
		h.mu.Lock()
		h.timer = nil
		h.lastBroadcastAt = time.Now()
		h.mu.Unlock()
		if h.broadcast != nil {
			h.broadcast(h.Event())
		}
	})
	h.mu.Unlock()
}

// Stop cancels any pending throttle timer.
func (h *Health) Stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
}
