package zentty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const WorklanePollInterval = 5 * time.Second

// Worklane is the safe, UI-facing view of a Zentty worklane. It intentionally
// contains no socket paths, pane tokens, or full working directories.
type Worklane struct {
	ID          string `json:"id"`
	Order       int    `json:"order"`
	IsFocused   bool   `json:"isFocused"`
	Room        string `json:"room"`
	PaneCount   int    `json:"paneCount"`
	windowID    string
	windowOrder int
	socketKey   string
}

type worklaneEntry struct {
	ID            string `json:"id"`
	IsFocused     bool   `json:"isFocused"`
	FocusedPaneID string `json:"focusedPaneID"`
	Title         string `json:"title"`
	Name          string `json:"name"`
	Order         int    `json:"order"`
	PaneCount     int    `json:"paneCount"`
	WindowID      string `json:"windowID"`
}

type listedPane struct {
	ID         string `json:"id"`
	WorklaneID string `json:"worklaneID"`
	Title      string `json:"title"`
	Directory  string `json:"workingDirectory"`
}

type listedWindow struct {
	ID    string `json:"id"`
	Order int    `json:"order"`
}

type socketInfo struct{ cli string }

// WorklaneCatalog polls the user's local Zentty IPC sockets. PanesBySession
// maps hook records to their current live worklane, so moving a pane updates
// the session association and closing a pane/lane clears it.
type WorklaneCatalog struct {
	homeDir        string
	lookPath       func(string) (string, error)
	mu             sync.RWMutex
	rooms          []Worklane
	panesBySession map[string]string
	listeners      []func([]Worklane, map[string]string)
}

func NewWorklaneCatalog(homeDir string, lookPath func(string) (string, error)) *WorklaneCatalog {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return &WorklaneCatalog{homeDir: homeDir, lookPath: lookPath, panesBySession: map[string]string{}}
}

func (c *WorklaneCatalog) Snapshot() []Worklane {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]Worklane(nil), c.rooms...)
}

func (c *WorklaneCatalog) SessionAssociations() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return cloneAssociations(c.panesBySession)
}

func (c *WorklaneCatalog) Has(id string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, room := range c.rooms {
		if room.ID == id {
			return true
		}
	}
	return false
}

func (c *WorklaneCatalog) OnChange(fn func([]Worklane, map[string]string)) {
	if fn == nil {
		return
	}
	c.mu.Lock()
	c.listeners = append(c.listeners, fn)
	c.mu.Unlock()
}

// Run publishes an initial catalog and then refreshes it at the configured
// cadence. Failed sockets are omitted from the next complete snapshot.
func (c *WorklaneCatalog) Run(ctx context.Context) {
	ticker := time.NewTicker(WorklanePollInterval)
	defer ticker.Stop()
	for {
		c.Refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Refresh queries every discovered socket concurrently. A socket that cannot
// answer within ProbeTimeout contributes no lanes to the resulting snapshot.
func (c *WorklaneCatalog) Refresh(ctx context.Context) bool {
	sockets := c.discoverSockets()
	type result struct {
		rooms    []Worklane
		paneLane map[string]string
	}
	results := make(chan result, len(sockets))
	var wg sync.WaitGroup
	for socket, info := range sockets {
		wg.Add(1)
		go func(socket string, info socketInfo) {
			defer wg.Done()
			r, p, err := querySocket(ctx, info.cli, socket)
			if err == nil {
				results <- result{r, p}
			}
		}(socket, info)
	}
	go func() { wg.Wait(); close(results) }()

	var rooms []Worklane
	paneLane := make(map[string]string)
	for got := range results {
		rooms = append(rooms, got.rooms...)
		for pane, lane := range got.paneLane {
			paneLane[pane] = lane
		}
	}
	if rooms == nil {
		rooms = []Worklane{}
	}
	sort.Slice(rooms, func(i, j int) bool {
		if rooms[i].windowOrder != rooms[j].windowOrder {
			return rooms[i].windowOrder < rooms[j].windowOrder
		}
		if rooms[i].windowID != rooms[j].windowID {
			return rooms[i].windowID < rooms[j].windowID
		}
		if rooms[i].socketKey != rooms[j].socketKey {
			return rooms[i].socketKey < rooms[j].socketKey
		}
		if rooms[i].Order != rooms[j].Order {
			return rooms[i].Order < rooms[j].Order
		}
		return rooms[i].ID < rooms[j].ID
	})

	records, err := ReadPaneRecords(filepath.Join(c.homeDir, DirName))
	if err != nil {
		records = nil
	}
	bySession := make(map[string]string)
	for _, record := range records {
		if lane := paneLane[record.PaneID]; lane != "" {
			bySession[record.SessionID] = lane
		}
	}

	c.mu.Lock()
	changed := !sameRooms(c.rooms, rooms) || !sameAssociations(c.panesBySession, bySession)
	if changed {
		c.rooms, c.panesBySession = rooms, bySession
		listeners := append([]func([]Worklane, map[string]string){}, c.listeners...)
		roomsCopy, assocCopy := append([]Worklane(nil), rooms...), cloneAssociations(bySession)
		c.mu.Unlock()
		for _, listener := range listeners {
			listener(roomsCopy, assocCopy)
		}
		return true
	}
	c.mu.Unlock()
	return false
}

func (c *WorklaneCatalog) discoverSockets() map[string]socketInfo {
	out := make(map[string]socketInfo)
	for socket, cli := range DiscoverSocketCLIs(c.homeDir, c.lookPath) {
		out[socket] = socketInfo{cli: cli}
	}
	return out
}

// DiscoverSocketCLIs returns live local IPC sockets and their validated CLI
// paths. It is shared with the hire path so catalogue and launch use the same
// per-user instance discovery rules.
func DiscoverSocketCLIs(officeHome string, lookPath func(string) (string, error)) map[string]string {
	bySocket := make(map[string]socketInfo)
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	defaultCLI, _ := lookPath("zentty")
	if defaultCLI == "" {
		defaultCLI = DefaultCLIPath
	}
	records, err := ReadPaneRecords(filepath.Join(officeHome, DirName))
	if err == nil {
		for _, record := range records {
			if record.Socket == "" || !isZenttySocket(record.Socket) {
				continue
			}
			cli := record.CLI
			if cli == "" {
				cli = defaultCLI
			}
			bySocket[record.Socket] = socketInfo{cli: cli}
		}
	}
	if userHome, err := os.UserHomeDir(); err == nil {
		paths, _ := filepath.Glob(filepath.Join(userHome, ".config", "zentty", "run", "ipc-*", "zentty.sock"))
		for _, path := range paths {
			if isZenttySocket(path) {
				if _, ok := bySocket[path]; !ok {
					bySocket[path] = socketInfo{cli: defaultCLI}
				}
			}
		}
	}
	out := make(map[string]string, len(bySocket))
	for socket, info := range bySocket {
		out[socket] = info.cli
	}
	return out
}

func isZenttySocket(path string) bool {
	if !filepath.IsAbs(path) || filepath.Base(path) != "zentty.sock" || strings.Contains(path, "..") {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0 && info.Mode()&os.ModeSymlink == 0
}

func querySocket(parent context.Context, cli, socket string) ([]Worklane, map[string]string, error) {
	lanesCtx, cancel := context.WithTimeout(parent, ProbeTimeout)
	cmd := exec.CommandContext(lanesCtx, cli, "worklane", "list", "--json")
	cmd.Env = CommandEnv(socket)
	data, err := cmd.Output()
	cancel()
	if err != nil {
		return nil, nil, err
	}
	var entries []worklaneEntry
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return nil, nil, errors.New("invalid worklane list")
	}

	panesCtx, cancelPanes := context.WithTimeout(parent, ProbeTimeout)
	cmd = exec.CommandContext(panesCtx, cli, "list", "--json", "panes")
	cmd.Env = CommandEnv(socket)
	paneData, paneErr := cmd.Output()
	cancelPanes()
	if paneErr != nil {
		return nil, nil, paneErr
	}
	var panes []listedPane
	if err := json.Unmarshal(paneData, &panes); err != nil || panes == nil {
		return nil, nil, errors.New("invalid pane list")
	}

	windowOrder := make(map[string]int)
	windowsCtx, cancelWindows := context.WithTimeout(parent, ProbeTimeout)
	cmd = exec.CommandContext(windowsCtx, cli, "list", "--json", "windows")
	cmd.Env = CommandEnv(socket)
	windowData, windowErr := cmd.Output()
	cancelWindows()
	if windowErr == nil {
		var windows []listedWindow
		if json.Unmarshal(windowData, &windows) == nil {
			for _, window := range windows {
				windowOrder[window.ID] = window.Order
			}
		}
	}

	byPane := make(map[string]listedPane, len(panes))
	paneLane := make(map[string]string, len(panes))
	for _, pane := range panes {
		byPane[pane.ID] = pane
		if pane.ID != "" && pane.WorklaneID != "" {
			paneLane[pane.ID] = pane.WorklaneID
		}
	}
	rooms := make([]Worklane, 0, len(entries))
	for _, lane := range entries {
		if !worklanePattern.MatchString(lane.ID) {
			continue
		}
		name := strings.TrimSpace(lane.Title)
		if name == "" {
			name = strings.TrimSpace(lane.Name)
		}
		focused, hasFocused := byPane[lane.FocusedPaneID]
		if name == "" && hasFocused {
			name = cleanWorklanePaneTitle(focused.Title)
		}
		if name == "" && lane.Order > 0 {
			name = fmt.Sprintf("Worklane %d", lane.Order)
		}
		if name == "" {
			name = "Worklane"
		}
		name = truncateWorklaneName(name)
		if hasFocused {
			if folder := filepath.Base(strings.TrimSpace(focused.Directory)); folder != "" && folder != "." && folder != string(filepath.Separator) {
				name += " · " + folder
			}
		}
		paneCount := lane.PaneCount
		if paneCount == 0 {
			for _, pane := range panes {
				if pane.WorklaneID == lane.ID {
					paneCount++
				}
			}
		}
		rooms = append(rooms, Worklane{ID: lane.ID, Order: lane.Order, IsFocused: lane.IsFocused, Room: name, PaneCount: paneCount, windowID: lane.WindowID, windowOrder: windowOrder[lane.WindowID], socketKey: socket})
	}
	return rooms, paneLane, nil
}

func cleanWorklanePaneTitle(title string) string {
	title = strings.TrimSpace(title)
	for _, spinner := range []string{"✳", "✢", "✻", "✱", "✽"} {
		if strings.HasPrefix(title, spinner) {
			title = strings.TrimSpace(strings.TrimPrefix(title, spinner))
			break
		}
	}
	return title
}

func truncateWorklaneName(name string) string {
	r := []rune(name)
	if len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return name
}

func sameRooms(a, b []Worklane) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
func sameAssociations(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
func cloneAssociations(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
