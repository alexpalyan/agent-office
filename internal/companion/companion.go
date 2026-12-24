package companion

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alexpalyan/agent-office/internal/agy"
	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/stateclient"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/transcript"
	"github.com/alexpalyan/agent-office/internal/zentty"
	"github.com/coder/websocket"
)

const (
	minBackoff = 1 * time.Second
	maxBackoff = 30 * time.Second
)

// Config configures the client-side companion runner.
type Config struct {
	Client          auth.ClientConfig
	HomeDir         string
	ClaudeDir       string
	TasksDir        string
	TeamsDir        string
	AgyPresenceDir  string
	AgyLogDir       string
	TranscriptRoots []string
	PollInterval    time.Duration
}

// Runner maintains the outbound WebSocket from a paired client account to the office server,
// streaming local session/task/agy state and answering server transcript requests read-only.
type Runner struct {
	cfg Config

	mu               sync.Mutex
	knownTranscripts map[string]string // "<origin>/<sid>" -> local .jsonl path
	activeAgyIDs     map[string]bool   // active raw agy conversation IDs on this account
	conn             *websocket.Conn
	sendCh           chan []byte
}

// NewRunner creates a Runner for cfg.
func NewRunner(cfg Config) *Runner {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if len(cfg.TranscriptRoots) == 0 {
		if cfg.ClaudeDir != "" {
			cfg.TranscriptRoots = append(cfg.TranscriptRoots, filepath.Join(cfg.ClaudeDir, "projects"))
		}
		if cfg.HomeDir != "" {
			cfg.TranscriptRoots = append(cfg.TranscriptRoots,
				filepath.Join(cfg.HomeDir, ".codex", "sessions"),
				filepath.Join(cfg.HomeDir, ".gemini", "antigravity-cli", "brain"),
			)
		}
	}
	return &Runner{
		cfg:              cfg,
		knownTranscripts: make(map[string]string),
		activeAgyIDs:     make(map[string]bool),
	}
}

// SetKnownTranscript registers a local transcript path for sessionID (used by tests or local watchers).
func (r *Runner) SetKnownTranscript(sessionID, path string) {
	if !strings.HasPrefix(sessionID, r.cfg.Client.Name+"/") {
		sessionID = r.cfg.Client.Name + "/" + sessionID
	}
	r.mu.Lock()
	if path == "" {
		delete(r.knownTranscripts, sessionID)
	} else {
		r.knownTranscripts[sessionID] = path
	}
	r.mu.Unlock()
}

// Run connects to the office server and reconnects with exponential backoff until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	backoff := minBackoff
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := r.runOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			backoff = minBackoff
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (r *Runner) wsURL() string {
	u := strings.TrimRight(r.cfg.Client.URL, "/")
	if strings.HasPrefix(u, "https://") {
		return "wss://" + strings.TrimPrefix(u, "https://") + "/companion/ws"
	}
	return "ws://" + strings.TrimPrefix(u, "http://") + "/companion/ws"
}

func (r *Runner) runOnce(ctx context.Context) error {
	if _, exists, err := auth.LoadClientConfig(r.cfg.HomeDir); err != nil || !exists {
		if err != nil {
			return err
		}
		return errors.New("client config unavailable")
	}
	paneClient, paneErr := stateclient.New(r.cfg.HomeDir, 0)
	if paneErr != nil {
		return paneErr
	}
	zentty.SetPaneSource(&zentty.PaneSource{
		Get: func(session string) (zentty.PaneRecord, bool, error) {
			p, e := paneClient.GetPane(session)
			if e != nil {
				var apiErr *stateclient.APIError
				if errors.As(e, &apiErr) && apiErr.Status == http.StatusNotFound {
					return zentty.PaneRecord{}, false, nil
				}
				return zentty.PaneRecord{}, false, e
			}
			return paneRecordFromState(*p), true, nil
		},
		List: func() ([]zentty.PaneRecord, error) {
			panes, e := paneClient.ListPanes("", "")
			if e != nil {
				return nil, e
			}
			out := make([]zentty.PaneRecord, 0, len(panes))
			for _, p := range panes {
				out = append(out, paneRecordFromState(p))
			}
			return out, nil
		},
		Put:    func(p zentty.PaneRecord) error { return paneClient.PutPane(paneStateFromRecord(p)) },
		Delete: func(session string) error { return paneClient.DeletePane(session) },
	})
	defer zentty.SetPaneSource(nil)
	dialCtx, cancelDial := context.WithTimeout(ctx, 5*time.Second)
	defer cancelDial()

	// Auth key goes in Sec-WebSocket-Protocol subprotocol (never in URL).
	conn, _, err := websocket.Dial(dialCtx, r.wsURL(), &websocket.DialOptions{
		Subprotocols: []string{"agent-office", "agent-office.token." + r.cfg.Client.Key},
		HTTPHeader:   http.Header{"Authorization": []string{"Bearer " + r.cfg.Client.Key}},
	})
	if err != nil {
		return err
	}

	sendCh := make(chan []byte, 64)
	r.mu.Lock()
	r.conn = conn
	r.sendCh = sendCh
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		if r.conn == conn {
			r.conn = nil
			r.sendCh = nil
		}
		r.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()

	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Start local read-only watchers and send full initial state on connect/reconnect.
	if r.cfg.ClaudeDir != "" {
		regDir := filepath.Join(r.cfg.ClaudeDir, "sessions")
		rw := state.NewRegistryWatcher(regDir, func(entries map[string]state.RegistryEntry) {
			r.sendRegistry(entries)
		})
		rw.Start(r.cfg.PollInterval)
		defer rw.Stop()

		tasksDir := r.cfg.TasksDir
		if tasksDir == "" {
			tasksDir = filepath.Join(r.cfg.ClaudeDir, "tasks")
		}
		teamsDir := r.cfg.TeamsDir
		if teamsDir == "" {
			teamsDir = filepath.Join(r.cfg.ClaudeDir, "teams")
		}
		tw := state.NewTasksWatcher(tasksDir, teamsDir, func(sid string, board *state.TaskBoard) {
			r.sendTaskBoard(sid, board)
		})
		tw.Start(r.cfg.PollInterval, func() map[string]string { return map[string]string{} })
		defer tw.Stop()
	}

	if r.cfg.AgyLogDir != "" {
		lw := agy.NewLogWatcher(r.cfg.AgyLogDir, r.hasActiveAgy, func(ent agy.LogEntry) {
			r.enqueue(map[string]any{"type": "agy_log", "entry": ent})
		})
		lw.Start(agy.DefaultLogPoll)
		defer lw.Stop()
	}

	if r.cfg.AgyPresenceDir != "" {
		go r.presenceLoop(connCtx)
	}
	if r.cfg.HomeDir != "" {
		go r.zenttyPanesLoop(connCtx)
	}

	go func() {
		for {
			select {
			case msg := <-sendCh:
				if err := conn.Write(connCtx, websocket.MessageText, msg); err != nil {
					cancel()
					return
				}
			case <-connCtx.Done():
				return
			}
		}
	}()

	for {
		_, data, err := conn.Read(connCtx)
		if err != nil {
			return err
		}
		r.handleServerMessage(data)
	}
}

func paneRecordFromState(p statedb.Pane) zentty.PaneRecord {
	return zentty.PaneRecord{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, Token: p.Token, Socket: p.Socket, WorklaneID: p.WorklaneID, CLI: p.CLI, UpdatedAt: time.UnixMilli(p.UpdatedAt).UTC()}
}
func paneStateFromRecord(p zentty.PaneRecord) statedb.Pane {
	return statedb.Pane{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, Token: p.Token, Socket: p.Socket, WorklaneID: p.WorklaneID, CLI: p.CLI, UpdatedAt: p.UpdatedAt.UnixMilli()}
}

func (r *Runner) zenttyPanesLoop(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var previous string
	sent := false
	for {
		client, err := stateclient.New(r.cfg.HomeDir, 0)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				continue
			}
		}
		panes, err := client.ListPanes("", "")
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				continue
			}
		}
		records := make([]zentty.PaneRecord, 0, len(panes))
		for _, pane := range panes {
			records = append(records, paneRecordFromState(pane))
		}
		live := zentty.LivePanesFromRecords(ctx, records)
		ids := make([]string, 0, len(live))
		for id := range live {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		key := strings.Join(ids, "\n")
		if !sent || key != previous {
			r.enqueue(map[string]any{"type": "zentty_panes", "sessionIds": ids})
			previous, sent = key, true
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Runner) hasActiveAgy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.activeAgyIDs) > 0
}

func (r *Runner) presenceLoop(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		r.probePresence(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Runner) probePresence(ctx context.Context) {
	r.mu.Lock()
	ids := make([]string, 0, len(r.activeAgyIDs))
	for id := range r.activeAgyIDs {
		ids = append(ids, id)
	}
	r.mu.Unlock()

	if len(ids) == 0 {
		return
	}
	live, ok := agy.LiveIDs(ctx, r.cfg.AgyPresenceDir, ids, agy.DefaultProbeTimeout)
	if !ok {
		return
	}
	var liveList []string
	for id, isLive := range live {
		if isLive {
			liveList = append(liveList, id)
		}
	}
	r.enqueue(map[string]any{
		"type":    "agy_presence",
		"liveIds": liveList,
	})
}

func (r *Runner) sendRegistry(entries map[string]state.RegistryEntry) {
	origin := r.cfg.Client.Name
	scoped := make(map[string]state.RegistryEntry, len(entries))
	for rawSID, e := range entries {
		scopedSID := origin + "/" + rawSID
		e.SessionID = scopedSID
		scoped[scopedSID] = e
		if tp := r.findLocalTranscript(rawSID); tp != "" {
			r.SetKnownTranscript(scopedSID, tp)
		}
	}
	r.enqueue(map[string]any{
		"type":    "registry",
		"entries": scoped,
	})
}

func (r *Runner) sendTaskBoard(rawSID string, board *state.TaskBoard) {
	scopedSID := r.cfg.Client.Name + "/" + rawSID
	var outBoard *state.TaskBoard
	if board != nil {
		b := *board
		b.SessionID = scopedSID
		outBoard = &b
	}
	r.enqueue(map[string]any{
		"type":      "task_board",
		"sessionId": scopedSID,
		"board":     outBoard,
	})
}

func (r *Runner) handleServerMessage(data []byte) {
	var msg struct {
		Type           string `json:"type"`
		RequestID      string `json:"requestId"`
		SessionID      string `json:"sessionId"`
		Client         string `json:"client"`
		Tool           string `json:"tool"`
		Text           string `json:"text"`
		AfterInterrupt bool   `json:"afterInterrupt"`
		SessionState   string `json:"sessionState"`
		NeedsYouKind   string `json:"needsYouKind"`
		LastTurnEndAt  int64  `json:"lastTurnEndAt"`
		TranscriptPath string `json:"transcriptPath"`
		SinceAtMs      int64  `json:"sinceAtMs"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	if msg.RequestID == "" || msg.SessionID == "" {
		return
	}
	if msg.Type == "deliver_prompt" || msg.Type == "interrupt" || msg.Type == "steer_codex" {
		go func() {
			result := control.Result{Reason: "bad-session"}
			if strings.Contains(msg.SessionID, "/") {
				result = control.Result{Reason: "bad-session"}
			} else if msg.Type == "interrupt" && msg.Tool != "claude" && msg.Tool != "codex" && msg.Tool != "antigravity" {
				result = control.Result{Reason: "unsupported-tool"}
			} else if (msg.Type == "deliver_prompt" && msg.Tool != "codex" && msg.Tool != "antigravity") || (msg.Type == "steer_codex" && msg.Tool != "codex") {
				result = control.Result{Reason: "unsupported-tool"}
			} else {
				request := control.Request{SessionID: msg.SessionID, Tool: msg.Tool, Text: msg.Text, AfterInterrupt: msg.AfterInterrupt, SessionState: msg.SessionState, NeedsYouKind: msg.NeedsYouKind, LastTurnEndAt: msg.LastTurnEndAt}
				if msg.Type == "steer_codex" {
					result = control.SteerCodexDuringTurn(context.Background(), msg.SessionID, msg.Text)
				} else if msg.Type == "interrupt" {
					result = control.Interrupt(context.Background(), request)
				} else {
					request := control.Request{SessionID: msg.SessionID, Tool: msg.Tool, Text: msg.Text, AfterInterrupt: msg.AfterInterrupt, SessionState: msg.SessionState, NeedsYouKind: msg.NeedsYouKind, LastTurnEndAt: msg.LastTurnEndAt}
					result = control.Deliver(context.Background(), request)
				}
			}
			responseType := "deliver_result"
			if msg.Type == "interrupt" || msg.Type == "steer_codex" {
				responseType = "interrupt_result"
			}
			if msg.Type == "steer_codex" {
				responseType = "steer_result"
			}
			r.enqueue(map[string]any{"type": responseType, "requestId": msg.RequestID, "ok": result.OK, "reason": result.Reason})
		}()
		return
	}
	if msg.Type == "async_questions_request" {
		if msg.Client != "codex" || !strings.HasPrefix(msg.SessionID, r.cfg.Client.Name+"/") || !transcript.Exists(msg.TranscriptPath, r.cfg.TranscriptRoots) {
			return
		}
		questions := transcript.ReadCodexAsyncQuestions(msg.TranscriptPath, r.cfg.TranscriptRoots, msg.SinceAtMs)
		r.enqueue(map[string]any{
			"type": "async_questions_response", "requestId": msg.RequestID,
			"sessionId": msg.SessionID, "asyncQuestions": questions,
		})
		return
	}
	if msg.Type != "transcript_request" {
		return
	}
	if !strings.HasPrefix(msg.SessionID, r.cfg.Client.Name+"/") {
		return
	}

	// Only read transcripts of known local sessions, using locally resolved path (never from server).
	r.mu.Lock()
	localPath := r.knownTranscripts[msg.SessionID]
	r.mu.Unlock()
	if localPath == "" {
		rawSID := strings.TrimPrefix(msg.SessionID, r.cfg.Client.Name+"/")
		localPath = r.findLocalTranscript(rawSID)
		if localPath != "" {
			r.SetKnownTranscript(msg.SessionID, localPath)
		}
	}

	var entries []transcript.Entry
	if localPath != "" {
		entries = transcript.ReadTailFor(localPath, r.cfg.TranscriptRoots, msg.Client, transcript.DefaultMaxEntries)
	}
	r.enqueue(map[string]any{
		"type":       "transcript_response",
		"requestId":  msg.RequestID,
		"sessionId":  msg.SessionID,
		"transcript": entries,
	})
}

func (r *Runner) findLocalTranscript(rawSID string) string {
	if r.cfg.ClaudeDir == "" || rawSID == "" || strings.ContainsAny(rawSID, `/\`) || rawSID == "." || rawSID == ".." {
		return ""
	}
	projectsDir := filepath.Join(r.cfg.ClaudeDir, "projects")
	projDirs, err := os.ReadDir(projectsDir)
	if err != nil {
		return ""
	}
	targetName := rawSID + ".jsonl"
	for _, pd := range projDirs {
		if !pd.IsDir() {
			continue
		}
		candidate := filepath.Join(projectsDir, pd.Name(), targetName)
		if st, err := os.Stat(candidate); err == nil && st.Mode().IsRegular() {
			return candidate
		}
	}
	return ""
}

func (r *Runner) enqueue(payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	r.mu.Lock()
	ch := r.sendCh
	r.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- b:
	default:
	}
}
