package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/alexpalyan/agent-office/internal/agy"
	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/transcript"
	"github.com/coder/websocket"
)

// CompanionStatus tracks whether a client's companion is currently connected.
type CompanionStatus struct {
	Online     bool  `json:"online"`
	LastSeenAt int64 `json:"lastSeenAt,omitempty"`
}

type companionConn struct {
	origin string
	conn   *websocket.Conn
	send   chan []byte
}

type transcriptWaiter struct {
	origin    string
	sessionID string
	ch        chan []transcript.Entry
}

type asyncQuestionsWaiter struct {
	origin    string
	sessionID string
	ch        chan []transcript.AsyncQuestion
}

type deliveryWaiter struct {
	origin string
	ch     chan control.Result
}

// CompanionHub manages authenticated client companion WebSockets and transcript RPCs.
type CompanionHub struct {
	mu         sync.Mutex
	conns      map[string]*companionConn
	status     map[string]CompanionStatus
	pending    map[string]*transcriptWaiter
	questions  map[string]*asyncQuestionsWaiter
	deliveries map[string]*deliveryWaiter
}

// NewCompanionHub creates a CompanionHub.
func NewCompanionHub() *CompanionHub {
	return &CompanionHub{
		conns:      make(map[string]*companionConn),
		status:     make(map[string]CompanionStatus),
		pending:    make(map[string]*transcriptWaiter),
		questions:  make(map[string]*asyncQuestionsWaiter),
		deliveries: make(map[string]*deliveryWaiter),
	}
}

// DeliverPrompt asks the authenticated companion for origin to deliver text to a local session.
func (h *CompanionHub) DeliverPrompt(ctx context.Context, origin, scopedSessionID, tool, text string, afterInterrupt bool, main state.SessionMain) control.Result {
	extra := map[string]any{"text": text, "afterInterrupt": afterInterrupt}
	addOfficeState(extra, main)
	return h.requestControl(ctx, origin, scopedSessionID, tool, "deliver_prompt", extra, 20*time.Second)
}

// InterruptSession asks the owning companion to send Escape to a local pane.
func (h *CompanionHub) InterruptSession(ctx context.Context, origin, scopedSessionID, tool string, main state.SessionMain) control.Result {
	extra := map[string]any{}
	addOfficeState(extra, main)
	return h.requestControl(ctx, origin, scopedSessionID, tool, "interrupt", extra, 10*time.Second)
}

func addOfficeState(extra map[string]any, main state.SessionMain) {
	extra["sessionState"] = main.State
	extra["lastTurnEndAt"] = main.LastTurnEndAt
	if main.NeedsYou != nil {
		extra["needsYouKind"] = main.NeedsYou.Kind
	}
}

// SteerCodexDuringTurn asks the owning companion to perform screen-checked Codex steering.
func (h *CompanionHub) SteerCodexDuringTurn(ctx context.Context, origin, scopedSessionID, text string) control.Result {
	return h.requestControl(ctx, origin, scopedSessionID, "codex", "steer_codex", map[string]any{"text": text}, 10*time.Second)
}

func (h *CompanionHub) requestControl(ctx context.Context, origin, scopedSessionID, tool, kind string, extra map[string]any, timeout time.Duration) control.Result {
	prefix := origin + "/"
	if h == nil || origin == "" || !strings.HasPrefix(scopedSessionID, prefix) {
		return control.Result{Reason: "bad-session"}
	}
	rawID := strings.TrimPrefix(scopedSessionID, prefix)
	if rawID == "" || strings.Contains(rawID, "/") {
		return control.Result{Reason: "bad-session"}
	}
	h.mu.Lock()
	cc := h.conns[origin]
	h.mu.Unlock()
	if cc == nil {
		return control.Result{Reason: "companion-offline"}
	}
	reqID, err := auth.RandomHex(8)
	if err != nil {
		return control.Result{Reason: "request-failed"}
	}
	body := map[string]any{"type": kind, "requestId": reqID, "sessionId": rawID, "tool": tool}
	for key, value := range extra {
		body[key] = value
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return control.Result{Reason: "request-failed"}
	}
	w := &deliveryWaiter{origin: origin, ch: make(chan control.Result, 1)}
	h.mu.Lock()
	h.deliveries[reqID] = w
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.deliveries, reqID)
		h.mu.Unlock()
	}()
	select {
	case cc.send <- payload:
	default:
		return control.Result{Reason: "companion-unavailable"}
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case result := <-w.ch:
		return result
	case <-waitCtx.Done():
		return control.Result{Reason: "companion-timeout"}
	}
}

func (h *CompanionHub) deliverResult(origin, reqID string, result control.Result) {
	if h == nil || reqID == "" || origin == "" {
		return
	}
	h.mu.Lock()
	w := h.deliveries[reqID]
	if w != nil && w.origin != origin {
		w = nil
	}
	h.mu.Unlock()
	if w != nil {
		select {
		case w.ch <- result:
		default:
		}
	}
}

// Status returns the current online status for client origin.
func (h *CompanionHub) Status(origin string) CompanionStatus {
	if h == nil || origin == "" {
		return CompanionStatus{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status[origin]
}

// CloseByClient closes any active companion connection for origin.
func (h *CompanionHub) CloseByClient(origin string) {
	if h == nil || origin == "" {
		return
	}
	h.mu.Lock()
	cc := h.conns[origin]
	if cc != nil {
		delete(h.conns, origin)
		st := h.status[origin]
		st.Online = false
		h.status[origin] = st
	}
	h.mu.Unlock()

	if cc != nil {
		_ = cc.conn.Close(websocket.StatusPolicyViolation, "client revoked")
	}
}

// RequestTranscript asks the companion for origin to read the tail of sessionID's transcript.
// Never sends requests to another client's companion or for sessions without "<origin>/".
func (h *CompanionHub) RequestTranscript(ctx context.Context, origin, sessionID string, client ...string) []transcript.Entry {
	if h == nil || origin == "" || !strings.HasPrefix(sessionID, origin+"/") {
		return nil
	}
	h.mu.Lock()
	cc := h.conns[origin]
	h.mu.Unlock()
	if cc == nil {
		return nil
	}

	reqID, err := auth.RandomHex(8)
	if err != nil {
		return nil
	}
	clientName := ""
	if len(client) > 0 {
		clientName = client[0]
	}
	payload, err := json.Marshal(map[string]any{
		"type": "transcript_request", "requestId": reqID,
		"sessionId": sessionID, "client": clientName,
	})
	if err != nil {
		return nil
	}

	w := &transcriptWaiter{
		origin:    origin,
		sessionID: sessionID,
		ch:        make(chan []transcript.Entry, 1),
	}
	h.mu.Lock()
	h.pending[reqID] = w
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.pending, reqID)
		h.mu.Unlock()
	}()

	select {
	case cc.send <- payload:
	default:
		return nil
	}

	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	select {
	case entries := <-w.ch:
		return entries
	case <-waitCtx.Done():
		return nil
	}
}

func (h *CompanionHub) deliverTranscript(origin, reqID, sessionID string, entries []transcript.Entry) {
	if reqID == "" || !strings.HasPrefix(sessionID, origin+"/") {
		return
	}
	h.mu.Lock()
	w := h.pending[reqID]
	if w != nil && (w.origin != origin || w.sessionID != sessionID) {
		w = nil
	}
	h.mu.Unlock()
	if w != nil {
		select {
		case w.ch <- entries:
		default:
		}
	}
}

// RequestAsyncQuestions asks only the owning companion to parse questions from
// its locally validated rollout. The companion returns question text only.
func (h *CompanionHub) RequestAsyncQuestions(ctx context.Context, origin, sessionID, client, transcriptPath string, sinceAtMs int64) []transcript.AsyncQuestion {
	if h == nil || origin == "" || client != "codex" || transcriptPath == "" || !strings.HasPrefix(sessionID, origin+"/") {
		return nil
	}
	h.mu.Lock()
	cc := h.conns[origin]
	h.mu.Unlock()
	if cc == nil {
		return nil
	}
	reqID, err := auth.RandomHex(8)
	if err != nil {
		return nil
	}
	payload, err := json.Marshal(map[string]any{
		"type": "async_questions_request", "requestId": reqID, "sessionId": sessionID,
		"client": client, "transcriptPath": transcriptPath, "sinceAtMs": sinceAtMs,
	})
	if err != nil {
		return nil
	}
	w := &asyncQuestionsWaiter{origin: origin, sessionID: sessionID, ch: make(chan []transcript.AsyncQuestion, 1)}
	h.mu.Lock()
	h.questions[reqID] = w
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.questions, reqID)
		h.mu.Unlock()
	}()
	select {
	case cc.send <- payload:
	default:
		return nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	select {
	case questions := <-w.ch:
		return questions
	case <-waitCtx.Done():
		return nil
	}
}

func (h *CompanionHub) deliverAsyncQuestions(origin, reqID, sessionID string, questions []transcript.AsyncQuestion) {
	if h == nil || reqID == "" || origin == "" || !strings.HasPrefix(sessionID, origin+"/") {
		return
	}
	h.mu.Lock()
	w := h.questions[reqID]
	if w != nil && (w.origin != origin || w.sessionID != sessionID) {
		w = nil
	}
	h.mu.Unlock()
	if w != nil {
		select {
		case w.ch <- questions:
		default:
		}
	}
}

func (s *Server) authenticateCompanionWS(r *http.Request) (auth.ClientRecord, bool) {
	if s.clients == nil {
		return auth.ClientRecord{}, false
	}
	if rec, ok := s.clients.AuthedClient(r, nil, time.Now().UnixMilli()); ok {
		return rec, true
	}
	if tok := wsTokenFrom(r); tok != "" {
		if rec, ok := s.clients.MatchKey(tok); ok {
			return rec, true
		}
	}
	return auth.ClientRecord{}, false
}

func (s *Server) handleCompanionWS(w http.ResponseWriter, r *http.Request) {
	if !isAllowedHost(r.Host) {
		http.Error(w, "Forbidden host", http.StatusMisdirectedRequest)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && !s.isAllowedOrigin(origin) {
		http.Error(w, "Forbidden origin", http.StatusForbidden)
		return
	}
	clientRec, ok := s.authenticateCompanionWS(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if s.companion == nil {
		http.Error(w, "Companion hub unavailable", http.StatusServiceUnavailable)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{"agent-office"},
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20) // 1 MiB

	origin := clientRec.Name
	cc := &companionConn{
		origin: origin,
		conn:   conn,
		send:   make(chan []byte, 32),
	}

	nowMs := time.Now().UnixMilli()
	s.companion.mu.Lock()
	prev := s.companion.conns[origin]
	s.companion.conns[origin] = cc
	s.companion.status[origin] = CompanionStatus{Online: true, LastSeenAt: nowMs}
	s.companion.mu.Unlock()
	if prev != nil {
		_ = prev.conn.Close(websocket.StatusNormalClosure, "replaced by new companion connection")
	}

	defer func() {
		cleared := false
		s.companion.mu.Lock()
		if s.companion.conns[origin] == cc {
			delete(s.companion.conns, origin)
			s.companion.status[origin] = CompanionStatus{Online: false, LastSeenAt: time.Now().UnixMilli()}
			cleared = true
		}
		s.companion.mu.Unlock()
		if cleared && s.office != nil {
			s.office.ClearRemoteControllableSessions(origin)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	go func() {
		for {
			select {
			case msg := <-cc.send:
				if err := conn.Write(ctx, websocket.MessageText, msg); err != nil {
					cancel()
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		s.companion.mu.Lock()
		st := s.companion.status[origin]
		st.Online = true
		st.LastSeenAt = time.Now().UnixMilli()
		s.companion.status[origin] = st
		s.companion.mu.Unlock()

		s.handleCompanionMessage(origin, data)
	}
}

func (s *Server) handleCompanionMessage(origin string, data []byte) {
	var msg struct {
		Type           string                         `json:"type"`
		Entries        map[string]state.RegistryEntry `json:"entries"`
		LiveIDs        []string                       `json:"liveIds"`
		SessionIDs     []string                       `json:"sessionIds"`
		LogEntry       *agy.LogEntry                  `json:"entry"`
		SessionID      string                         `json:"sessionId"`
		Board          *state.TaskBoard               `json:"board"`
		RequestID      string                         `json:"requestId"`
		Transcript     []transcript.Entry             `json:"transcript"`
		AsyncQuestions []transcript.AsyncQuestion     `json:"asyncQuestions"`
		OK             bool                           `json:"ok"`
		Reason         string                         `json:"reason"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}

	switch msg.Type {
	case "registry":
		if s.office != nil {
			s.office.ApplyRegistryForOrigin(origin, msg.Entries)
		}
	case "agy_presence":
		if s.office != nil {
			live := make(map[string]bool, len(msg.LiveIDs))
			for _, id := range msg.LiveIDs {
				live[id] = true
			}
			s.office.EndExitedAgySessionsForOrigin(origin, live)
		}
	case "zentty_panes":
		if s.office != nil {
			prefix := origin + "/"
			scoped := make([]string, 0, len(msg.SessionIDs))
			for _, id := range msg.SessionIDs {
				if strings.HasPrefix(id, prefix) {
					if len(id) > len(prefix) && !strings.Contains(strings.TrimPrefix(id, prefix), "/") {
						scoped = append(scoped, id)
					}
					continue
				}
				if id != "" && !strings.Contains(id, "/") {
					scoped = append(scoped, prefix+id)
				}
			}
			s.office.SetRemoteControllableSessions(origin, scoped)
		}
	case "agy_log":
		if s.office != nil && msg.LogEntry != nil {
			s.office.HandleAgyLogEntryForOrigin(origin, *msg.LogEntry)
		}
	case "task_board":
		if s.office != nil && strings.HasPrefix(msg.SessionID, origin+"/") {
			s.office.ApplyCompanionTaskBoard(origin, msg.SessionID, msg.Board)
			if s.hub != nil {
				s.hub.Broadcast(map[string]any{
					"type":      "task_board",
					"sessionId": msg.SessionID,
					"board":     msg.Board,
					"timestamp": time.Now().UnixMilli(),
				})
			}
		}
	case "transcript_response":
		if s.companion != nil {
			s.companion.deliverTranscript(origin, msg.RequestID, msg.SessionID, msg.Transcript)
		}
	case "async_questions_response":
		if s.companion != nil {
			s.companion.deliverAsyncQuestions(origin, msg.RequestID, msg.SessionID, msg.AsyncQuestions)
		}
	case "deliver_result":
		if s.companion != nil {
			s.companion.deliverResult(origin, msg.RequestID, control.Result{OK: msg.OK, Reason: msg.Reason})
		}
	case "interrupt_result":
		if s.companion != nil {
			s.companion.deliverResult(origin, msg.RequestID, control.Result{OK: msg.OK, Reason: msg.Reason})
		}
	case "steer_result":
		if s.companion != nil {
			s.companion.deliverResult(origin, msg.RequestID, control.Result{OK: msg.OK, Reason: msg.Reason})
		}
	}
}

func (s *Server) handleGetCompanionStatus(w http.ResponseWriter, r *http.Request, _ []byte) {
	ar := authFromRequest(r)
	if ar.kind != authClient || s.companion == nil {
		writeJSON(w, http.StatusOK, CompanionStatus{Online: false})
		return
	}
	writeJSON(w, http.StatusOK, s.companion.Status(ar.clientName))
}
