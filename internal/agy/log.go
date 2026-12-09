package agy

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultLogPoll   = 1 * time.Second
	DefaultLogRecent = 10 * time.Minute
	MaxLogReadBytes  = 256 * 1024
	MaxCarryBytes    = 64 * 1024
)

var (
	surfacingRe = regexp.MustCompile(`^Surfacing tool confirmation:\s*"[^"]*"\s+at step (\d+)\b`)
	resolvedRe  = regexp.MustCompile(`^Tool confirmation for conversation (\S+) step (\d+)\b(.*)$`)
	cancelledRe = regexp.MustCompile(`^Cancel requested for cascade ([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:\s|$)`)
	approvedRe  = regexp.MustCompile(`\bapproved=(true|false)\b`)
)

// LogEntry represents a parsed event from agy's cli-*.log.
type LogEntry struct {
	Kind           string
	ConversationID string
	Step           int
	HasApproved    bool
	Approved       bool
}

// ParseLogLine parses a single glog line from agy's cli-*.log.
func ParseLogLine(line string) *LogEntry {
	if line == "" {
		return nil
	}
	sep := strings.Index(line, "] ")
	if sep == -1 {
		return nil
	}
	text := strings.TrimSpace(line[sep+2:])
	if m := surfacingRe.FindStringSubmatch(text); m != nil {
		step, err := strconv.Atoi(m[1])
		if err != nil {
			return nil
		}
		return &LogEntry{Kind: "surfacing", Step: step}
	}
	if m := resolvedRe.FindStringSubmatch(text); m != nil {
		step, err := strconv.Atoi(m[2])
		if err != nil {
			return nil
		}
		ent := &LogEntry{
			Kind:           "resolved",
			ConversationID: m[1],
			Step:           step,
		}
		if app := approvedRe.FindStringSubmatch(m[3]); app != nil {
			ent.HasApproved = true
			ent.Approved = app[1] == "true"
		}
		return ent
	}
	if m := cancelledRe.FindStringSubmatch(text); m != nil {
		return &LogEntry{Kind: "cancelled", ConversationID: m[1]}
	}
	return nil
}

type logFileState struct {
	offset int64
	carry  string
}

// LogSource abstracts watching antigravity CLI logs (local files or client satellite).
type LogSource interface {
	Start(pollInterval time.Duration)
	Stop()
}

var _ LogSource = (*LogWatcher)(nil)

// LogWatcher incrementally tails recent cli-*.log files in allowedDir while hasActiveAgy() is true.
type LogWatcher struct {
	mu           sync.Mutex
	dir          string
	hasActiveAgy func() bool
	onEntry      func(LogEntry)
	recentAge    time.Duration
	files        map[string]*logFileState
	startedAt    time.Time
	watching     bool
	stopCh       chan struct{}
}

// NewLogWatcher creates a LogWatcher for dir.
func NewLogWatcher(dir string, hasActiveAgy func() bool, onEntry func(LogEntry)) *LogWatcher {
	return &LogWatcher{
		dir:          dir,
		hasActiveAgy: hasActiveAgy,
		onEntry:      onEntry,
		recentAge:    DefaultLogRecent,
		files:        make(map[string]*logFileState),
	}
}

// Start begins polling dir for new log lines.
func (w *LogWatcher) Start(pollInterval time.Duration) {
	if pollInterval <= 0 {
		pollInterval = DefaultLogPoll
	}
	w.mu.Lock()
	if w.watching {
		w.mu.Unlock()
		return
	}
	w.watching = true
	w.startedAt = time.Now()
	w.seedExistingLocked()
	w.stopCh = make(chan struct{})
	stop := w.stopCh
	w.mu.Unlock()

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

// Stop halts background log tailing.
func (w *LogWatcher) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.watching {
		return
	}
	w.watching = false
	close(w.stopCh)
}

// Scan reads newly appended bytes from recent cli-*.log files inside dir.
func (w *LogWatcher) Scan() {
	if w.hasActiveAgy != nil && !w.hasActiveAgy() {
		return
	}
	realDir, logs := w.listRecentLogs(false)
	if realDir == "" {
		return
	}

	seen := make(map[string]bool, len(logs))
	w.mu.Lock()
	startedAt := w.startedAt
	for _, l := range logs {
		seen[l.path] = true
		if _, ok := w.files[l.path]; !ok {
			// Files that existed before Start() start at EOF so old history is never replayed.
			offset := int64(0)
			if !startedAt.IsZero() && l.modTime.Before(startedAt) {
				offset = l.size
			}
			w.files[l.path] = &logFileState{offset: offset}
		}
	}
	for p := range w.files {
		if !seen[p] {
			if _, err := os.Stat(p); err != nil {
				delete(w.files, p)
			}
		}
	}
	w.mu.Unlock()

	for _, l := range logs {
		w.readAppended(l.path, l.size)
	}
}

type logCandidate struct {
	path    string
	size    int64
	modTime time.Time
}

func (w *LogWatcher) listRecentLogs(includeOld bool) (string, []logCandidate) {
	if w.dir == "" {
		return "", nil
	}
	realDir, err := filepath.EvalSymlinks(w.dir)
	if err != nil {
		return "", nil
	}
	entries, err := os.ReadDir(realDir)
	if err != nil {
		return realDir, nil
	}
	cutoff := time.Now().Add(-w.recentAge)
	var out []logCandidate
	for _, de := range entries {
		if de.IsDir() || !strings.HasPrefix(de.Name(), "cli-") || !strings.HasSuffix(de.Name(), ".log") {
			continue
		}
		cand := filepath.Join(realDir, de.Name())
		realFile, err := filepath.EvalSymlinks(cand)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(realDir, realFile)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		info, err := os.Stat(realFile)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if !includeOld && info.ModTime().Before(cutoff) {
			continue
		}
		out = append(out, logCandidate{path: realFile, size: info.Size(), modTime: info.ModTime()})
	}
	return realDir, out
}

func (w *LogWatcher) seedExistingLocked() {
	// Seed ALL existing cli-*.log files (even older than recentAge) at EOF so they never replay history.
	_, logs := w.listRecentLogs(true)
	for _, l := range logs {
		w.files[l.path] = &logFileState{offset: l.size}
	}
}

func (w *LogWatcher) readAppended(path string, size int64) {
	w.mu.Lock()
	st := w.files[path]
	if st == nil {
		st = &logFileState{}
		w.files[path] = st
	}
	if size < st.offset {
		st.offset = 0
		st.carry = ""
	}
	offset := st.offset
	carry := st.carry
	w.mu.Unlock()

	if size <= offset {
		return
	}
	toRead := size - offset
	if toRead > MaxLogReadBytes {
		// Cap read size per pass; skip ahead to the last MaxLogReadBytes if huge.
		offset = size - MaxLogReadBytes
		toRead = MaxLogReadBytes
		carry = ""
	}

	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return
	}
	buf := make([]byte, toRead)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return
	}
	if n <= 0 {
		return
	}

	chunk := carry + string(buf[:n])
	lines := strings.Split(chunk, "\n")
	newCarry := lines[len(lines)-1]
	if len(newCarry) > MaxCarryBytes {
		newCarry = newCarry[len(newCarry)-MaxCarryBytes:]
	}
	lines = lines[:len(lines)-1]

	w.mu.Lock()
	st.offset = offset + int64(n)
	st.carry = newCarry
	w.mu.Unlock()

	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if parsed := ParseLogLine(line); parsed != nil && w.onEntry != nil {
			w.onEntry(*parsed)
		}
	}
}
