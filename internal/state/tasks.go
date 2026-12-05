package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const MaxBoardTasks = 200

var safeSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)

// TaskCounts summarizes task states on a board.
type TaskCounts struct {
	Pending    int `json:"pending"`
	InProgress int `json:"in_progress"`
	Completed  int `json:"completed"`
}

// TaskItem is one task on a session's kanban board.
type TaskItem struct {
	ID          string   `json:"id"`
	Subject     string   `json:"subject"`
	Description string   `json:"description,omitempty"`
	ActiveForm  string   `json:"activeForm,omitempty"`
	Status      string   `json:"status"`
	BlockedBy   []string `json:"blockedBy"`
	Owner       string   `json:"owner,omitempty"`
}

// TaskBoard represents a session's task board.
type TaskBoard struct {
	SessionID string     `json:"sessionId"`
	BoardID   string     `json:"boardId,omitempty"`
	Project   string     `json:"project,omitempty"`
	Tasks     []TaskItem `json:"tasks"`
	Counts    TaskCounts `json:"counts"`
	UpdatedAt int64      `json:"updatedAt"`
}

// TasksSource abstracts the source of session task boards (local files or client satellite).
type TasksSource interface {
	Start(pollInterval time.Duration, getProjects func() map[string]string)
	Stop()
	Boards(withDescription bool) []TaskBoard
	Status(sessionID string, withDescription bool) map[string]any
}

var _ TasksSource = (*TasksWatcher)(nil)

// TasksWatcher reads Claude Code task directories ($CLAUDE_CONFIG_DIR/tasks/<sessionId>/*.json).
type TasksWatcher struct {
	mu         sync.Mutex
	tasksDir   string
	teamsDir   string
	watching   bool
	lastScanAt *int64
	boards     map[string]TaskBoard
	onBoard    func(sessionID string, board *TaskBoard)
	stopCh     chan struct{}
}

// NewTasksWatcher creates a TasksWatcher.
func NewTasksWatcher(tasksDir, teamsDir string, onBoard func(sessionID string, board *TaskBoard)) *TasksWatcher {
	return &TasksWatcher{
		tasksDir: tasksDir,
		teamsDir: teamsDir,
		boards:   make(map[string]TaskBoard),
		onBoard:  onBoard,
	}
}

// Start begins periodic polling of task directories for active sessions.
func (w *TasksWatcher) Start(pollInterval time.Duration, activeSessions func() map[string]string) {
	w.mu.Lock()
	if w.watching {
		w.mu.Unlock()
		return
	}
	w.watching = true
	w.stopCh = make(chan struct{})
	stop := w.stopCh
	w.mu.Unlock()

	w.Scan(activeSessions())
	go func() {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				w.Scan(activeSessions())
			case <-stop:
				return
			}
		}
	}()
}

// Stop halts background polling.
func (w *TasksWatcher) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.watching {
		return
	}
	w.watching = false
	close(w.stopCh)
}

// Scan reads task boards for active sessionID -> projectName pairs.
func (w *TasksWatcher) Scan(sessions map[string]string) {
	nowMs := time.Now().UnixMilli()
	next := make(map[string]TaskBoard)
	for sid, proj := range sessions {
		if !safeSessionIDRe.MatchString(sid) {
			continue
		}
		if board, ok := readBoardDir(filepath.Join(w.tasksDir, sid), sid, proj); ok {
			next[sid] = board
		}
	}

	w.mu.Lock()
	w.lastScanAt = &nowMs
	prev := w.boards
	w.boards = next
	cb := w.onBoard
	w.mu.Unlock()

	if cb == nil {
		return
	}
	for sid, b := range next {
		old, had := prev[sid]
		if !had || old.UpdatedAt != b.UpdatedAt || len(old.Tasks) != len(b.Tasks) {
			bCopy := redactBoard(b)
			cb(sid, &bCopy)
		}
	}
	for sid := range prev {
		if _, exists := next[sid]; !exists {
			cb(sid, nil)
		}
	}
}

// Boards returns all non-empty boards (most recently updated first), with descriptions stripped unless withDescription is true.
func (w *TasksWatcher) Boards(withDescription bool) []TaskBoard {
	w.mu.Lock()
	defer w.mu.Unlock()

	out := make([]TaskBoard, 0, len(w.boards))
	for _, b := range w.boards {
		if withDescription {
			out = append(out, b)
		} else {
			out = append(out, redactBoard(b))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out
}

// Status returns metadata + boards for GET /tasks.
func (w *TasksWatcher) Status(sessionID string, withDescription bool) map[string]any {
	boards := w.Boards(withDescription)
	if sessionID != "" {
		var filtered []TaskBoard
		for _, b := range boards {
			if b.SessionID == sessionID {
				filtered = append(filtered, b)
			}
		}
		boards = filtered
	}
	if boards == nil {
		boards = []TaskBoard{}
	}
	w.mu.Lock()
	watching := w.watching
	lastScan := w.lastScanAt
	w.mu.Unlock()

	return map[string]any{
		"dir":        w.tasksDir,
		"running":    watching,
		"watching":   watching,
		"lastScanAt": lastScan,
		"boards":     boards,
	}
}

func redactBoard(b TaskBoard) TaskBoard {
	tasks := make([]TaskItem, len(b.Tasks))
	for i, t := range b.Tasks {
		t.Description = ""
		tasks[i] = t
	}
	b.Tasks = tasks
	return b
}

func readBoardDir(dir, sessionID, project string) (TaskBoard, bool) {
	dirInfo, err := os.Stat(dir)
	if err != nil || !dirInfo.IsDir() {
		return TaskBoard{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return TaskBoard{}, false
	}
	newest := dirInfo.ModTime().UnixMilli()
	var items []TaskItem
	var counts TaskCounts

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() > 64*1024 {
			continue
		}
		if mt := info.ModTime().UnixMilli(); mt > newest {
			newest = mt
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		status, _ := doc["status"].(string)
		switch status {
		case "pending":
			counts.Pending++
		case "in_progress":
			counts.InProgress++
		case "completed":
			counts.Completed++
		default:
			continue
		}
		id := clampStr(doc["id"], 40)
		if id == "" {
			if n, ok := toInt(doc["id"]); ok {
				id = strconv.Itoa(n)
			} else {
				id = strings.TrimSuffix(e.Name(), ".json")
			}
		}
		subject := clampStr(doc["subject"], 200)
		if subject == "" {
			continue
		}
		item := TaskItem{
			ID:          id,
			Subject:     subject,
			Description: clampStr(doc["description"], 4000),
			ActiveForm:  clampStr(doc["activeForm"], 200),
			Status:      status,
			BlockedBy:   extractIDList(doc["blockedBy"]),
			Owner:       clampStr(doc["owner"], 80),
		}
		items = append(items, item)
		if len(items) >= MaxBoardTasks {
			break
		}
	}
	if len(items) == 0 {
		return TaskBoard{}, false
	}
	return TaskBoard{
		SessionID: sessionID,
		Project:   project,
		Tasks:     items,
		Counts:    counts,
		UpdatedAt: newest,
	}, true
}

func extractIDList(raw any) []string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if len(out) >= 50 {
			break
		}
		if s, ok := v.(string); ok && s != "" {
			out = append(out, clampStr(s, 40))
		} else if n, ok := toInt(v); ok {
			out = append(out, strconv.Itoa(n))
		}
	}
	return out
}
