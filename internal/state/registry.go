package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const BotSessionName = "agent-office-bot"

// RegistryEntry represents one live process entry from ~/.claude/sessions/<pid>.json.
type RegistryEntry struct {
	SessionID       string `json:"sessionId"`
	PID             int    `json:"pid"`
	CWD             string `json:"cwd,omitempty"`
	Name            string `json:"name,omitempty"`
	NameSource      string `json:"nameSource,omitempty"`
	Status          string `json:"status,omitempty"`
	Kind            string `json:"kind,omitempty"`
	Version         string `json:"version,omitempty"`
	StartedAt       int64  `json:"startedAt,omitempty"`
	StatusUpdatedAt int64  `json:"statusUpdatedAt,omitempty"`
}

// RegistrySnapshot mirrors GET /registry.
type RegistrySnapshot struct {
	Dir        string                 `json:"dir"`
	Watching   bool                   `json:"watching"`
	LastScanAt *int64                 `json:"lastScanAt"`
	Count      int                    `json:"count"`
	Entries    []RegistrySnapshotItem `json:"entries"`
}

// RegistrySnapshotItem is one entry in GET /registry.
type RegistrySnapshotItem struct {
	SessionID string `json:"sessionId"`
	PID       int    `json:"pid"`
	Name      string `json:"name,omitempty"`
	Status    string `json:"status,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Hooked    bool   `json:"hooked"`
}

// PIDAlive checks whether pid is a running process (EPERM means alive, owned by another user).
func PIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// RegistrySource abstracts the source of live session registry entries (local files or client satellite).
type RegistrySource interface {
	Start(pollInterval time.Duration)
	Stop()
	Snapshot(isHooked func(sessionID string) bool) RegistrySnapshot
}

var _ RegistrySource = (*RegistryWatcher)(nil)

// RegistryWatcher scans CLAUDE_CONFIG_DIR/sessions/*.json to reconcile Claude Code sessions.
type RegistryWatcher struct {
	mu         sync.Mutex
	dir        string
	watching   bool
	lastScanAt *int64
	entries    map[string]RegistryEntry
	pidAlive   func(int) bool
	onEntries  func(entries map[string]RegistryEntry)
	stopCh     chan struct{}
}

// NewRegistryWatcher creates a RegistryWatcher for dir.
func NewRegistryWatcher(dir string, onEntries func(entries map[string]RegistryEntry)) *RegistryWatcher {
	return &RegistryWatcher{
		dir:       dir,
		entries:   make(map[string]RegistryEntry),
		pidAlive:  PIDAlive,
		onEntries: onEntries,
	}
}

// Start begins periodic scanning of the registry directory.
func (w *RegistryWatcher) Start(pollInterval time.Duration) {
	w.mu.Lock()
	if w.watching {
		w.mu.Unlock()
		return
	}
	w.watching = true
	w.stopCh = make(chan struct{})
	stop := w.stopCh
	w.mu.Unlock()

	w.Scan()
	go func() {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				w.Scan()
			case <-stop:
				return
			}
		}
	}()
}

// Stop halts the background scanner.
func (w *RegistryWatcher) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.watching {
		return
	}
	w.watching = false
	close(w.stopCh)
}

// Scan reads the registry directory once and invokes onEntries with live entries.
func (w *RegistryWatcher) Scan() {
	dirEntries, err := os.ReadDir(w.dir)
	next := make(map[string]RegistryEntry)
	if err == nil {
		for _, de := range dirEntries {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
				continue
			}
			p := filepath.Join(w.dir, de.Name())
			info, err := de.Info()
			if err != nil || info.Size() > 64*1024 {
				continue
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var e RegistryEntry
			if err := json.Unmarshal(raw, &e); err != nil || e.SessionID == "" || e.PID <= 0 {
				continue
			}
			if e.Name == BotSessionName {
				continue
			}
			if !w.pidAlive(e.PID) {
				continue
			}
			next[e.SessionID] = e
		}
	}

	nowMs := time.Now().UnixMilli()
	w.mu.Lock()
	w.lastScanAt = &nowMs
	w.entries = next
	cb := w.onEntries
	w.mu.Unlock()

	if cb != nil {
		cb(next)
	}
}

// Snapshot returns the current RegistrySnapshot for GET /registry.
func (w *RegistryWatcher) Snapshot(isHooked func(sessionID string) bool) RegistrySnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()

	items := make([]RegistrySnapshotItem, 0, len(w.entries))
	for _, e := range w.entries {
		hooked := false
		if isHooked != nil {
			hooked = isHooked(e.SessionID)
		}
		items = append(items, RegistrySnapshotItem{
			SessionID: e.SessionID,
			PID:       e.PID,
			Name:      e.Name,
			Status:    e.Status,
			Kind:      e.Kind,
			Hooked:    hooked,
		})
	}
	return RegistrySnapshot{
		Dir:        w.dir,
		Watching:   w.watching,
		LastScanAt: w.lastScanAt,
		Count:      len(items),
		Entries:    items,
	}
}
