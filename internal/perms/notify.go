package perms

import (
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/alexpalyan/agent-office/internal/i18n"
)

const (
	NotifyDelay    = 300 * time.Millisecond
	NotifyThrottle = 60 * time.Second
	maxNotifyName  = 48
)

var (
	ctrlCharsRe = regexp.MustCompile(`[\x{0000}-\x{001f}\x{007f}-\x{009f}\x{2028}\x{2029}]+`)
	toolNameRe  = regexp.MustCompile(`[^\w.:-]+`)
)

var toolLabels = map[string]string{
	"codex":       "Codex",
	"antigravity": "Antigravity",
	"gemini":      "Gemini CLI",
}

// Notifier sends throttled, debounced OS notifications when a permission wait starts.
type Notifier struct {
	mu        sync.Mutex
	notify    func(title, message string)
	isEnabled func() bool
	isPending func(id string) bool
	i18n      *i18n.Store
	delay     time.Duration
	throttle  time.Duration
	now       func() time.Time
	lastSent  map[string]time.Time
	timers    map[*time.Timer]struct{}
}

// NewNotifier creates a permission Notifier matching server/permission-notify.js.
func NewNotifier(
	i18nStore *i18n.Store,
	notifyFn func(title, message string),
	isEnabled func() bool,
	isPending func(id string) bool,
) *Notifier {
	if notifyFn == nil {
		notifyFn = SendMacNotification
	}
	return &Notifier{
		notify:    notifyFn,
		isEnabled: isEnabled,
		isPending: isPending,
		i18n:      i18nStore,
		delay:     NotifyDelay,
		throttle:  NotifyThrottle,
		now:       time.Now,
		lastSent:  make(map[string]time.Time),
		timers:    make(map[*time.Timer]struct{}),
	}
}

// Schedule waits Delay (300 ms), then notifies once if enabled, still pending, and not throttled.
func (n *Notifier) Schedule(rec PermissionRecord) {
	if n == nil || rec.ID == "" {
		return
	}
	n.mu.Lock()
	var t *time.Timer
	t = time.AfterFunc(n.delay, func() {
		n.mu.Lock()
		delete(n.timers, t)
		n.mu.Unlock()
		n.fire(rec)
	})
	n.timers[t] = struct{}{}
	n.mu.Unlock()
}

// CancelAll stops all pending notification timers.
func (n *Notifier) CancelAll() {
	if n == nil {
		return
	}
	n.mu.Lock()
	for t := range n.timers {
		t.Stop()
	}
	n.timers = make(map[*time.Timer]struct{})
	n.mu.Unlock()
}

func (n *Notifier) fire(rec PermissionRecord) {
	if (n.isEnabled != nil && !n.isEnabled()) || (n.isPending != nil && !n.isPending(rec.ID)) {
		return
	}
	now := n.now()
	n.mu.Lock()
	if last, ok := n.lastSent[rec.SessionID]; ok && now.Sub(last) < n.throttle {
		n.mu.Unlock()
		return
	}
	for sid, at := range n.lastSent {
		if now.Sub(at) >= n.throttle {
			delete(n.lastSent, sid)
		}
	}
	n.lastSent[rec.SessionID] = now
	n.mu.Unlock()

	title, msg := n.NotificationText(rec)
	n.notify(title, msg)
}

// NotifyTerminalAsk sends a throttled (60s per sessionId) OS notification for
// non-answerable tool asks (agy ask_question / file writes / surfacing).
// Never includes the question text itself.
func (n *Notifier) NotifyTerminalAsk(tool, sessionID, kind, project, toolName string) {
	if n == nil || sessionID == "" {
		return
	}
	if n.isEnabled != nil && !n.isEnabled() {
		return
	}
	now := n.now()
	n.mu.Lock()
	if last, ok := n.lastSent["term:"+sessionID]; ok && now.Sub(last) < n.throttle {
		n.mu.Unlock()
		return
	}
	n.lastSent["term:"+sessionID] = now
	n.mu.Unlock()

	t := func(key string, vars map[string]any) string {
		if n.i18n != nil {
			return n.i18n.T(key, vars)
		}
		return key
	}
	label := toolLabels[tool]
	if label == "" {
		label = tool
	}
	proj := cleanName(project)
	if proj == "" {
		proj = t("server.notify.aSession", nil)
	}
	title := t("server.notify.otherTitle", map[string]any{"client": label})
	var msg string
	if kind == "agent-input" {
		msg = t("server.notify.question", map[string]any{"project": proj})
	} else {
		_, msg = n.NotificationText(PermissionRecord{
			SessionID: sessionID,
			Project:   proj,
			ToolName:  toolName,
		})
	}
	n.notify(title, msg)
}

// NotificationText builds the localized title and message using only project/cwd and toolName.
func (n *Notifier) NotificationText(rec PermissionRecord) (string, string) {
	t := func(key string, vars map[string]any) string {
		if n != nil && n.i18n != nil {
			return n.i18n.T(key, vars)
		}
		return key
	}

	fromCwd := ""
	if rec.CWD != "" {
		fromCwd = filepath.Base(strings.TrimRight(rec.CWD, `/\`))
	}
	project := cleanName(rec.Project)
	if project == "" {
		project = cleanName(fromCwd)
	}
	if project == "" {
		project = t("server.notify.aSession", nil)
	}

	tool := cleanToolName(rec.ToolName, t("server.notify.aTool", nil))
	phrase := t(toolPhraseKey(tool), nil)

	title := t("server.notify.title", nil)
	if other := OtherToolLabel(rec.SessionID); other != "" {
		title = t("server.notify.otherTitle", map[string]any{"client": other})
	}
	msg := t("server.notify.message", map[string]any{
		"project": project,
		"tool":    tool,
		"phrase":  phrase,
	})
	return title, msg
}

// OtherToolLabel returns the display label for non-Claude sessions (e.g. "Antigravity"), or "".
func OtherToolLabel(sessionID string) string {
	idx := strings.IndexByte(sessionID, ':')
	if idx <= 0 {
		return ""
	}
	prefix := sessionID[:idx]
	return toolLabels[prefix]
}

func cleanName(val string) string {
	flat := strings.TrimSpace(ctrlCharsRe.ReplaceAllString(val, " "))
	if flat == "" {
		return ""
	}
	runes := []rune(flat)
	if len(runes) > maxNotifyName {
		return string(runes[:maxNotifyName-1]) + "…"
	}
	return flat
}

func cleanToolName(val, fallback string) string {
	cleaned := toolNameRe.ReplaceAllString(val, "")
	if len(cleaned) > maxNotifyName {
		cleaned = cleaned[:maxNotifyName]
	}
	if cleaned == "" {
		return fallback
	}
	return cleaned
}

func toolPhraseKey(tool string) string {
	switch tool {
	case "Bash", "PowerShell", "run_command":
		return "server.notify.bash"
	case "Write", "write_file", "write_to_file", "create_file":
		return "server.notify.write"
	case "Edit", "MultiEdit", "edit_file", "replace", "replace_file_content", "multi_replace_file_content", "apply_edits":
		return "server.notify.edit"
	case "NotebookEdit":
		return "server.notify.notebook"
	case "Read":
		return "server.notify.read"
	case "WebFetch":
		return "server.notify.fetch"
	case "WebSearch":
		return "server.notify.search"
	default:
		return "server.notify.other"
	}
}
