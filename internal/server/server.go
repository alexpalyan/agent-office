package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/perms"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/tools"
	"github.com/alexpalyan/agent-office/internal/transcript"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

const (
	maxJSONBodyBytes      = 10 * 1024
	maxEventBodyBytes     = 64 * 1024
	maxToolBodyBytes      = 1 << 20 // 1 MiB (TOOL_JSON_LIMIT)
	codexPermissionWaitMs = 600_000
	agyReplyWait          = 1500 * time.Millisecond
	agyReplyPollInterval  = 150 * time.Millisecond
)

// Server serves the embedded Agent Office UI, HTTP API, and /ws stream.
type Server struct {
	rt               config.Runtime
	bootAt           time.Time
	uiFS             fs.FS
	boundPort        int
	tokens           *auth.Tokens
	clients          *auth.ClientStore
	office           *state.Office
	hub              *Hub
	companion        *CompanionHub
	hire             HireService
	worklanes        *zentty.WorklaneCatalog
	stateDB          *statedb.DB
	videoPaused      bool
	promptLocksMu    sync.Mutex
	promptLocks      map[string]*sessionPromptLock
	interruptWaitMu  sync.Mutex
	interruptWaiters map[string]chan struct{}
}

type sessionPromptLock struct {
	mu   sync.Mutex
	refs int
}

// Options configures optional runtime subsystems for Server.
type Options struct {
	Tokens    *auth.Tokens
	Clients   *auth.ClientStore
	Office    *state.Office
	Hub       *Hub
	Hire      HireService
	Worklanes *zentty.WorklaneCatalog
	StateDB   *statedb.DB
}

// New creates a new Server instance.
func New(rt config.Runtime, uiFS fs.FS, opts ...Options) *Server {
	s := &Server{
		rt:        rt,
		bootAt:    time.Now(),
		uiFS:      uiFS,
		boundPort: rt.Port,
		hub:       NewHub(),
		companion: NewCompanionHub(),
	}
	if len(opts) > 0 {
		if opts[0].Tokens != nil {
			s.tokens = opts[0].Tokens
		}
		if opts[0].Clients != nil {
			s.clients = opts[0].Clients
		}
		if opts[0].Office != nil {
			s.office = opts[0].Office
		}
		if opts[0].Hub != nil {
			s.hub = opts[0].Hub
		}
		s.hire = opts[0].Hire
		s.worklanes = opts[0].Worklanes
		s.stateDB = opts[0].StateDB
	}
	if s.office != nil && s.office.RemoteTranscript == nil {
		s.office.RemoteTranscript = func(origin, sessionID, client string) []transcript.Entry {
			return s.companion.RequestTranscript(context.Background(), origin, sessionID, client)
		}
	}
	if s.office != nil && s.office.RemoteAsyncQuestions == nil {
		s.office.RemoteAsyncQuestions = func(origin, sessionID, client, transcriptPath string, sinceAtMs int64) []transcript.AsyncQuestion {
			return s.companion.RequestAsyncQuestions(context.Background(), origin, sessionID, client, transcriptPath, sinceAtMs)
		}
	}
	if s.office != nil {
		s.office.WorklaneFor = func(sessionID string) string {
			if s.worklanes == nil {
				return ""
			}
			return s.worklanes.SessionAssociations()[sessionID]
		}
	}
	s.syncOfficeHiredSessions()
	if s.worklanes != nil {
		s.worklanes.OnChange(func(rooms []zentty.Worklane, sessions map[string]string) {
			if s.office != nil {
				s.office.SetSessionWorklaneIDs(sessions)
			}
			if s.hub != nil {
				s.hub.BroadcastTrusted(map[string]any{"type": "worklanes", "worklanes": rooms})
			}
		})
	}
	return s
}

// Hub returns the server's WebSocket hub.
func (s *Server) Hub() *Hub {
	return s.hub
}

// CompanionOnline reports whether origin currently has an active companion WebSocket.
func (s *Server) CompanionOnline(origin string) bool {
	return s.companion != nil && s.companion.Status(origin).Online
}

// SetBoundPort updates the actual bound port (useful when port 0 is used in tests).
func (s *Server) SetBoundPort(port int) {
	s.boundPort = port
}

// Handler returns the root HTTP handler with security middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /config", s.handleConfig)
	mux.HandleFunc("GET /ws", s.handleWS)

	if s.office != nil {
		mux.HandleFunc("POST /event", s.requireToken(maxEventBodyBytes, s.handleEvent))
		mux.HandleFunc("POST /prompt-claim", s.requireToken(maxJSONBodyBytes, s.handlePromptClaim))
		mux.HandleFunc("POST /mod-ping", s.requireToken(maxJSONBodyBytes, s.handleModPing))
		mux.HandleFunc("POST /hook/{tool}", s.requireToken(maxToolBodyBytes, s.handleHookTool))
		mux.HandleFunc("POST /signal", s.requireToken(maxJSONBodyBytes, s.handleSignal))
		mux.HandleFunc("GET /signals", s.handleGetSignals)
		mux.HandleFunc("POST /status", s.requireToken(maxJSONBodyBytes, s.handlePostStatus))
		mux.HandleFunc("POST /state/panes", s.requireToken(8*1024, s.handlePutPane))
		mux.HandleFunc("GET /state/panes", s.requireToken(0, s.handleListPanes))
		mux.HandleFunc("GET /state/panes/{session}", s.requireToken(0, s.handleGetPane))
		mux.HandleFunc("DELETE /state/panes/{session}", s.requireToken(0, s.handleDeletePane))
		mux.HandleFunc("POST /state/launches", s.requireToken(maxJSONBodyBytes, s.handleCreateLaunch))
		mux.HandleFunc("POST /state/launches/{id}/claim", s.requireToken(0, s.handleClaimLaunch))
		mux.HandleFunc("POST /state/launches/{id}/ready", s.requireToken(maxJSONBodyBytes, s.handleReadyLaunch))
		mux.HandleFunc("POST /state/launches/{id}/failed", s.requireToken(0, s.handleFailLaunch))
		mux.HandleFunc("GET /state/launches/{id}/status", s.requireToken(0, s.handleLaunchStatus))
		mux.HandleFunc("DELETE /state/launches/{id}", s.requireToken(0, s.handleDeleteLaunch))
		mux.HandleFunc("POST /state/hired", s.requireToken(maxJSONBodyBytes, s.handlePutHired))
		mux.HandleFunc("GET /state/hired", s.requireToken(0, s.handleListHired))
		mux.HandleFunc("GET /state/hired/{pane}", s.requireToken(0, s.handleGetHired))
		mux.HandleFunc("GET /state/hired/{pane}/runtime", s.requireToken(0, s.handleGetHiredRuntime))
		mux.HandleFunc("GET /state/hired/{pane}/rehire", s.requireToken(0, s.handleGetHiredForRehire))
		mux.HandleFunc("PATCH /state/hired/{pane}", s.requireToken(maxJSONBodyBytes, s.handlePatchHired))
		mux.HandleFunc("DELETE /state/hired/{pane}", s.requireToken(0, s.handleDeleteHired))
		mux.HandleFunc("GET /status", s.handleGetStatus)
		mux.HandleFunc("GET /agents", s.handleGetAgents)
		mux.HandleFunc("GET /agents/{id}", s.handleGetAgentByID)
		mux.HandleFunc("GET /sessions", s.handleGetSessions)
		mux.HandleFunc("GET /roster", s.handleGetRoster)
		mux.HandleFunc("GET /registry", s.handleGetRegistry)
		mux.HandleFunc("GET /tasks", s.handleGetTasks)
		mux.HandleFunc("GET /recap", s.handleGetRecap)
		mux.HandleFunc("GET /settings", s.handleGetSettings)
		mux.HandleFunc("POST /settings", s.requireUi(maxJSONBodyBytes, s.handlePostSettings))
		mux.HandleFunc("GET /hire/options", s.requireUi(0, s.handleGetHireOptions))
		mux.HandleFunc("POST /hire", s.requireUi(maxJSONBodyBytes, s.handlePostHire))
		mux.HandleFunc("POST /hire/dismiss", s.requireUi(maxJSONBodyBytes, s.handlePostHireDismiss))

		// Permissions
		mux.HandleFunc("GET /permissions", s.handleGetPermissions)
		mux.HandleFunc("GET /permission/{id}", s.requireToken(0, s.handleGetPermissionByID))
		mux.HandleFunc("POST /permission/{id}", s.requireUi(maxJSONBodyBytes, s.handlePostPermissionByID))
		mux.HandleFunc("POST /sessions/{id}/interrupt", s.requireUi(0, s.handlePostInterrupt))
		mux.HandleFunc("POST /sessions/{id}/screen-answer", s.requireUi(maxJSONBodyBytes, s.handlePostScreenAnswer))
		mux.HandleFunc("POST /sessions/{id}/steer", s.requireUi(maxJSONBodyBytes, s.handlePostCodexSteer))

		// Chat
		mux.HandleFunc("GET /chat", s.handleGetChat)
		mux.HandleFunc("POST /chat", s.readBody(maxJSONBodyBytes, s.handlePostChat))
		mux.HandleFunc("POST /chat/reply", s.requireToken(maxJSONBodyBytes, s.handlePostChatReply))
		mux.HandleFunc("POST /chat/inbox/read", s.requireToken(maxJSONBodyBytes, s.handlePostChatInboxRead))
		mux.HandleFunc("POST /chat/seen", s.requireToken(maxJSONBodyBytes, s.handlePostChatSeen))
		mux.HandleFunc("POST /chat/react", s.requireToken(maxJSONBodyBytes, s.handlePostChatReact))
		mux.HandleFunc("POST /chat/video-mode", s.requireToken(maxJSONBodyBytes, s.handlePostChatVideoMode))
		mux.HandleFunc("POST /chat/typing", s.readBody(maxJSONBodyBytes, s.handlePostChatTyping))

		// Paired clients
		mux.HandleFunc("POST /clients/pair", s.requireUi(maxJSONBodyBytes, s.handlePostClientPair))
		mux.HandleFunc("GET /clients/pair/{id}", s.requireUi(0, s.handleGetClientPair))
		mux.HandleFunc("POST /clients/join", s.readBody(maxJSONBodyBytes, s.handlePostClientJoin))
		mux.HandleFunc("GET /clients", s.requireUi(0, s.handleGetClients))
		mux.HandleFunc("POST /clients/revoke", s.requireUi(maxJSONBodyBytes, s.handlePostClientRevoke))
		mux.HandleFunc("GET /companion/ws", s.handleCompanionWS)
		mux.HandleFunc("GET /companion/status", s.requireToken(0, s.handleGetCompanionStatus))
	}

	if s.uiFS != nil {
		fileServer := http.FileServer(http.FS(s.uiFS))
		mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else if r.URL.Path == "/" || r.URL.Path == "/index.html" {
				w.Header().Set("Cache-Control", "no-cache")
			}
			fileServer.ServeHTTP(w, r)
		})
	} else {
		mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusNotFound, map[string]string{
				"error": "Office UI not built.",
			})
		})
	}

	return s.securityMiddleware(mux)
}

func (s *Server) handlePostCodexSteer(w http.ResponseWriter, r *http.Request, body []byte) {
	var request struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(body, &request) != nil || strings.TrimSpace(request.Text) == "" || len([]rune(request.Text)) > 4000 {
		writeJSON(w, http.StatusBadRequest, control.Result{Reason: "bad-request"})
		return
	}
	id := r.PathValue("id")
	var session *state.Session
	for _, candidate := range s.office.SessionsList(false) {
		if candidate.ID == id {
			copy := candidate
			session = &copy
			break
		}
	}
	if session == nil || session.State != "active" || session.Client != "codex" || !session.Controllable || session.Main.State != "working" {
		writeJSON(w, http.StatusConflict, control.Result{Reason: "screen-changed"})
		return
	}
	unlock := s.lockPromptSession(id)
	defer unlock()
	var result control.Result
	if session.Origin != "" {
		result = s.companion.SteerCodexDuringTurn(r.Context(), session.Origin, id, request.Text)
	} else {
		result = control.SteerCodexDuringTurn(r.Context(), id, request.Text)
	}
	if !result.OK {
		writeJSON(w, http.StatusConflict, result)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleModPing(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	var body struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(rawBody, &body) != nil || body.SessionID == "" || strings.Contains(body.SessionID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed mod ping"})
		return
	}
	ar := authFromRequest(r)
	origin := ""
	sessionID := body.SessionID
	if ar.kind == authClient {
		if ar.clientName == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed mod ping"})
			return
		}
		origin = ar.clientName
		sessionID = scopeClientSessionID(origin, sessionID)
	}
	if !chat.SessionIDPattern.MatchString(sessionID) || !s.office.NoteModControlPing(sessionID, origin) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown Claude session"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	var snap state.HealthSnapshot
	if s.office != nil && s.office.Health != nil {
		snap = s.office.Health.Snapshot()
	} else {
		snap = state.HealthSnapshot{
			Status:      "ok",
			UIAvailable: s.uiFS != nil,
			Version:     config.Version,
			UptimeMs:    time.Since(s.bootAt).Milliseconds(),
		}
	}
	if challenge := r.URL.Query().Get("challenge"); challenge != "" && s.tokens != nil {
		snap.Proof = s.tokens.OfficeProof(challenge)
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleConfig(w http.ResponseWriter, _ *http.Request) {
	boss, configFile := config.LoadOfficeConfig(s.rt.ConfigDir)
	writeJSON(w, http.StatusOK, map[string]any{
		"port":       s.boundPort,
		"host":       s.rt.Host,
		"boss":       boss,
		"configFile": configFile,
		"version":    config.Version,
	})
}

func (s *Server) handleEvent(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	ar := authFromRequest(r)
	if ar.kind == authClient {
		scopeClientEvent(ar.clientName, body)
	} else {
		scopeClientEvent("", body)
	}
	resp, errMsg := s.office.IngestEvent(body)
	if errMsg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMsg})
		return
	}
	if typ, _ := body["type"].(string); typ == "session_started" || typ == "session_ended" || typ == "session_registry" {
		s.syncOfficeHiredSessions()
	}
	if permID, waitInfo, ok := s.office.OpenPermissionWait(body, 0); ok {
		resp["permissionId"] = permID
		resp["wait"] = waitInfo
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if typ, _ := body["type"].(string); typ == "session_turn_end" && body["claim"] == true {
		nonce, _ := body["nonce"].(string)
		sid, _ := body["sessionId"].(string)
		if nonce != "" && sid != "" {
			item, err := s.office.DeliverQueuedPrompt(sid)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "prompt queue unavailable"})
				return
			}
			if item != nil {
				if key := s.proofKey(ar); key != "" {
					resp["prompt"] = map[string]any{
						"id":    item.ID,
						"text":  item.Text,
						"proof": auth.PromptProofWithKey(key, nonce, item.ID, item.Text),
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePromptClaim(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	var body struct {
		SessionID string `json:"session_id"`
		Nonce     string `json:"nonce"`
	}
	if json.Unmarshal(rawBody, &body) != nil || body.SessionID == "" || len(body.Nonce) != 32 || !isHexString(body.Nonce) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed prompt claim"})
		return
	}
	ar := authFromRequest(r)
	sessionID := body.SessionID
	if ar.kind == authClient {
		if strings.Contains(sessionID, "/") || ar.clientName == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed prompt claim"})
			return
		}
		sessionID = scopeClientSessionID(ar.clientName, sessionID)
	} else if strings.Contains(sessionID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed prompt claim"})
		return
	}
	if !chat.SessionIDPattern.MatchString(sessionID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed prompt claim"})
		return
	}
	key := s.proofKey(ar)
	if key == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	if s.office.PromptQueue == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "prompt queue unavailable"})
		return
	}
	interrupt, item, err := s.office.PromptQueue.ClaimWithInterrupt(sessionID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "prompt queue unavailable"})
		return
	}
	if interrupt {
		name := s.office.NoteSessionInterrupted(sessionID)
		s.office.SystemLine(s.office.T("server.system.interruptedFromOffice", map[string]any{"name": name}))
	}
	if item != nil {
		s.office.NotePromptDelivered(sessionID, *item)
	}
	if !interrupt && item == nil {
		writeJSON(w, http.StatusOK, map[string]any{"interrupt": false})
		return
	}
	if interrupt {
		s.notifyInterruptClaimed(sessionID)
	}
	itemID, text := "", ""
	if item != nil {
		itemID, text = item.ID, item.Text
	}
	proof := auth.PromptClaimProofWithKey(key, body.Nonce, body.SessionID, itemID, text, interrupt)
	response := map[string]any{"sessionId": body.SessionID, "interrupt": interrupt, "proof": proof}
	if item != nil {
		response["id"], response["text"] = item.ID, item.Text
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleHookTool(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	tool := r.PathValue("tool")
	var payload map[string]any
	if len(rawBody) > 0 {
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			// Never 500 on strange/malformed hook payloads; check unknown tool first if needed.
			payload = nil
		}
	}
	ar := authFromRequest(r)
	nonce := r.URL.Query().Get("nonce")
	if len(nonce) != 32 || !isHexString(nonce) {
		nonce = ""
	}
	event := r.URL.Query().Get("event")
	askOffice := nonce != "" && s.office.AnswerPermissionsEnabled()
	translationPayload := payload
	remoteTranscriptPath := ""
	if tool == "antigravity" && payload != nil {
		if ar.kind == authClient {
			remoteTranscriptPath = tools.Short(payload["transcriptPath"], 400)
			if remoteTranscriptPath != "" {
				translationPayload = make(map[string]any, len(payload))
				for key, value := range payload {
					if key != "transcriptPath" {
						translationPayload[key] = value
					}
				}
			}
		} else if event == "Stop" && tools.Short(payload["transcriptPath"], 400) == "" {
			sessionID := "antigravity:" + tools.Short(payload["conversationId"], 200)
			if path := s.office.SessionTranscriptPath(sessionID); path != "" {
				translationPayload = make(map[string]any, len(payload)+1)
				for key, value := range payload {
					translationPayload[key] = value
				}
				translationPayload["transcriptPath"] = path
			}
		}
	}
	events, knownTool := tools.Translate(tool, translationPayload, event, askOffice)
	if !knownTool {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown tool: " + tool})
		return
	}
	for _, ev := range events {
		if remoteTranscriptPath != "" {
			ev["transcriptPath"] = remoteTranscriptPath
		}
	}
	count := 0
	var permID string
	var waitInfo perms.WaitInfo
	var claimedPrompt map[string]any
	var promptQueueErr error
	var agyReplySession, agyReplyPath string
	claimParam := r.URL.Query().Get("claim")
	isClaim := claimParam == "1" || claimParam == "true"
	toolWaitMs := toolPermissionWaitMs()
	if tool == "codex" && event == "PermissionRequest" {
		toolWaitMs = codexPermissionWaitMs
	}
	for _, ev := range events {
		ev["client"] = tool
		if ar.kind == authClient {
			scopeClientEvent(ar.clientName, ev)
		} else {
			scopeClientEvent("", ev)
		}
		if nonce != "" && ev["answerable"] == true {
			ev["nonce"] = nonce
		}
		if _, errMsg := s.office.IngestEvent(ev); errMsg != "" {
			continue
		}
		if typ, _ := ev["type"].(string); typ == "session_started" || typ == "session_ended" || typ == "session_registry" {
			s.syncOfficeHiredSessions()
		}
		count++
		if tool == "antigravity" && event == "Stop" && ar.kind != authClient && ev["type"] == "session_turn_end" {
			if text, _ := ev["text"].(string); text == "" {
				agyReplySession = tools.Short(ev["sessionId"], 120)
				agyReplyPath = tools.Short(ev["transcriptPath"], 400)
			}
		}
		if tool == "codex" && isClaim && nonce != "" && claimedPrompt == nil && ev["type"] == "session_turn_end" {
			if sid, _ := ev["sessionId"].(string); sid != "" {
				item, claimErr := s.office.DeliverQueuedPrompt(sid)
				if claimErr != nil {
					promptQueueErr = claimErr
				} else if item != nil {
					if key := s.proofKey(ar); key != "" {
						claimedPrompt = map[string]any{
							"id":    item.ID,
							"text":  item.Text,
							"proof": auth.PromptProofWithKey(key, nonce, item.ID, item.Text),
						}
					}
				}
			}
		}
		if pid, wi, ok := s.office.OpenPermissionWait(ev, toolWaitMs); ok && permID == "" {
			permID = pid
			waitInfo = wi
		}
		if ev["type"] == "session_needs_you" {
			kind, _ := ev["kind"].(string)
			if kind == "agent-input" || (kind == "permission" && ev["answerable"] != true) {
				s.office.NotifyTerminalAsk(tool, ev)
			}
		}
	}
	if promptQueueErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "prompt queue unavailable"})
		return
	}
	if count == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if agyReplySession != "" && agyReplyPath != "" {
		if home, err := os.UserHomeDir(); err == nil {
			turnEndAt := s.office.SessionTurnEndAt(agyReplySession)
			if turnEndAt != 0 {
				go s.pollAgyReply(agyReplySession, agyReplyPath, home, turnEndAt)
			}
		}
	}
	resp := map[string]any{"ok": true, "count": count}
	if permID != "" {
		resp["permissionId"] = permID
		resp["wait"] = waitInfo
	}
	if claimedPrompt != nil {
		resp["prompt"] = claimedPrompt
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) pollAgyReply(sessionID, transcriptPath, home string, turnEndAt int64) {
	ctx, cancel := context.WithTimeout(context.Background(), agyReplyWait)
	defer cancel()
	if reply := transcript.WaitForAgyReply(ctx, transcriptPath, home, agyReplyPollInterval); reply != "" {
		s.office.UpdateAgyLastReply(sessionID, transcriptPath, reply, turnEndAt)
	}
}

func (s *Server) syncOfficeHiredSessions() {
	if s.office == nil {
		return
	}
	if dismisser, ok := s.hire.(HireDismisser); ok {
		s.office.SetOfficeHiredSessions(dismisser.HiredSessions())
	}
}

func toolPermissionWaitMs() int64 {
	if raw := strings.TrimSpace(os.Getenv("AGENT_OFFICE_TOOL_PERMISSION_WAIT_MS")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	return 120_000
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return len(s) > 0
}

func (s *Server) handleSignal(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	// Accept either { signals: [...] } or a single signal object { kind: ... }.
	if _, hasSignals := body["signals"]; !hasSignals {
		body = map[string]any{
			"type":      "signal",
			"signals":   []any{body},
			"sessionId": body["sessionId"],
			"project":   body["project"],
			"agentId":   body["agentId"],
		}
	} else {
		body["type"] = "signal"
	}
	resp, errMsg := s.office.IngestEvent(body)
	if errMsg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMsg})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetSignals(w http.ResponseWriter, r *http.Request) {
	sinceMs, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	sessionID := r.URL.Query().Get("sessionId")
	withCmd := s.tokens != nil && s.tokens.TokenMatches(auth.BearerToken(r))
	signals := s.office.Signals.List(sinceMs, sessionID, withCmd)
	writeJSON(w, http.StatusOK, map[string]any{
		"signals": signals,
		"now":     time.Now().UnixMilli(),
	})
}

func (s *Server) handlePostStatus(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	ar := authFromRequest(r)
	if ar.kind == authClient {
		scopeClientEvent(ar.clientName, body)
	} else {
		scopeClientEvent("", body)
	}
	if errMsg := state.ValidateStatus(body); errMsg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMsg})
		return
	}
	if s.office == nil || s.office.Status == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "state-unavailable"})
		return
	}
	ev, err := s.office.Status.IngestChecked(body)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "state-unavailable"})
		return
	}
	if ev != nil && s.hub != nil {
		s.hub.Broadcast(ev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.office.Status.Summary())
}

func (s *Server) handleGetAgents(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"agents": s.office.LiveAgents(),
	})
}

func (s *Server) handleGetAgentByID(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	withText := s.tokens != nil && s.tokens.UIAuthed(r)
	data, ok := s.office.InspectAgent(id, withText)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown agent"})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleGetSessions(w http.ResponseWriter, r *http.Request) {
	withText := s.tokens != nil && s.tokens.TokenMatches(auth.BearerToken(r))
	trusted := s.tokens != nil && s.tokens.UIAuthed(r)
	sessions := s.office.SessionsListFor(withText, trusted)
	if !trusted {
		for i := range sessions {
			sessions[i].WorklaneID = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": sessions,
	})
}

func (s *Server) handleGetRoster(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"mcpServers":   []any{},
		"activeAgents": s.office.LiveAgents(),
	})
}

func (s *Server) handleGetRegistry(w http.ResponseWriter, _ *http.Request) {
	if s.office.Registry == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []any{}, "count": 0})
		return
	}
	writeJSON(w, http.StatusOK, s.office.Registry.Snapshot(s.office.IsHookedSession))
}

func (s *Server) handleGetTasks(w http.ResponseWriter, r *http.Request) {
	if s.office.Tasks == nil {
		writeJSON(w, http.StatusOK, map[string]any{"boards": []any{}})
		return
	}
	withDesc := s.tokens != nil && s.tokens.TokenMatches(auth.BearerToken(r))
	writeJSON(w, http.StatusOK, s.office.Tasks.Status(r.URL.Query().Get("sessionId"), withDesc))
}

func (s *Server) handleGetRecap(w http.ResponseWriter, r *http.Request) {
	date := r.URL.Query().Get("date")
	if date == "" {
		date = state.LocalDate(time.Now())
	} else if !state.IsRecapDate(date) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "date must be YYYY-MM-DD"})
		return
	}
	if s.office.Recap == nil {
		writeJSON(w, http.StatusOK, state.RecapStats{Date: date, Today: date == state.LocalDate(time.Now())})
		return
	}
	writeJSON(w, http.StatusOK, s.office.Recap.Get(date))
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.office.SettingsSnapshot())
}

func (s *Server) handlePostSettings(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	updated, status, errMsg := s.office.UpdateSettings(body)
	if errMsg != "" {
		writeJSON(w, status, map[string]string{"error": errMsg})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"logPrompts":        updated.LogPrompts,
		"answerPermissions": updated.AnswerPermissions,
		"notifyPermissions": updated.NotifyPermissions,
		"language":          updated.Language,
	})
}

func (s *Server) handleGetPermissions(w http.ResponseWriter, r *http.Request) {
	pending := s.office.Perms.Pending()
	if s.tokens == nil || !s.tokens.UIAuthed(r) {
		redacted := make([]perms.PermissionRecord, len(pending))
		for i, p := range pending {
			redacted[i] = perms.RedactPermission(p)
		}
		pending = redacted
	}
	writeJSON(w, http.StatusOK, map[string]any{"permissions": pending})
}

func (s *Server) handleGetPermissionByID(w http.ResponseWriter, r *http.Request, _ []byte) {
	id := r.PathValue("id")
	waitS, _ := strconv.Atoi(r.URL.Query().Get("wait"))
	if waitS < 0 {
		waitS = 0
	}
	if waitS > perms.MaxLongPollS {
		waitS = perms.MaxLongPollS
	}
	rec, ok := s.office.Perms.WaitFor(r.Context(), id, time.Duration(waitS)*time.Second)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown permission"})
		return
	}
	ar := authFromRequest(r)
	if ar.kind == authClient && rec.Origin != ar.clientName {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown permission"})
		return
	}
	resp := map[string]any{
		"status":   rec.Status,
		"deadline": rec.Deadline,
	}
	if rec.Decision != "" && rec.Nonce != "" {
		if key := s.proofKey(ar); key != "" {
			resp["decision"] = rec.Decision
			resp["proof"] = auth.PermissionProofWithKey(key, rec.Nonce, rec.ID, rec.Decision)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePostPermissionByID(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	id := r.PathValue("id")
	var body struct {
		Decision string `json:"decision"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	rec, code, errMsg := s.office.Perms.Decide(id, body.Decision)
	if errMsg != "" {
		resp := map[string]any{"error": errMsg}
		if rec.Status != "" {
			resp["status"] = rec.Status
		}
		writeJSON(w, code, resp)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"permissionId": id,
		"status":       rec.Status,
	})
}

func (s *Server) handlePostInterrupt(w http.ResponseWriter, r *http.Request, _ []byte) {
	id := r.PathValue("id")
	var session *state.Session
	for _, candidate := range s.office.SessionsList(false) {
		if candidate.ID == id {
			copy := candidate
			session = &copy
			break
		}
	}
	if session == nil || session.State != "active" {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "reason": "not-found"})
		return
	}
	if !session.Stoppable || !ownedInterruptSession(*session) {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "reason": "no-channel"})
		return
	}
	if session.Controllable && session.Origin != "" && !s.CompanionOnline(session.Origin) {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "reason": "companion-offline"})
		return
	}
	tool := session.Client
	if tool == "" {
		tool = "claude"
	}
	unlock := s.lockPromptSession(session.ID)
	defer unlock()
	if tool == "claude" && session.ModControlUntil > time.Now().UnixMilli() {
		waiter := s.registerInterruptWaiter(session.ID)
		defer s.removeInterruptWaiter(session.ID, waiter)
		if s.stateDB == nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "reason": "state-unavailable"})
			return
		}
		if err := s.stateDB.PutInterrupt(statedb.Interrupt{SessionID: session.ID}); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "reason": "state-unavailable"})
			return
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-waiter:
			timer.Stop()
			writeJSON(w, http.StatusOK, control.Result{OK: true, Reason: "mod-claimed"})
			return
		case <-timer.C:
		}
		claimed, err := s.stateDB.ClaimInterrupt(session.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "reason": "state-unavailable"})
			return
		}
		if !claimed {
			writeJSON(w, http.StatusOK, control.Result{OK: true, Reason: "mod-claimed"})
			return
		}
		if !session.Controllable {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "reason": "no-channel"})
			return
		}
	}
	var result control.Result
	if session.Origin != "" {
		result = s.companion.InterruptSession(r.Context(), session.Origin, session.ID, tool, session.Main)
	} else {
		result = control.Interrupt(r.Context(), control.Request{SessionID: session.ID, Tool: tool, SessionState: session.Main.State, NeedsYouKind: needsYouKind(session.Main.NeedsYou), LastTurnEndAt: session.Main.LastTurnEndAt})
	}
	if !result.OK {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "reason": result.Reason})
		return
	}
	if result.Reason != "already-idle" {
		name := s.office.NoteSessionInterrupted(session.ID)
		s.office.SystemLine(s.office.T("server.system.interruptedFromOffice", map[string]any{"name": name}))
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handlePostScreenAnswer(w http.ResponseWriter, r *http.Request, body []byte) {
	var request struct {
		Label string `json:"label"`
	}
	if json.Unmarshal(body, &request) != nil || request.Label == "" {
		writeJSON(w, http.StatusBadRequest, control.Result{Reason: "bad-request"})
		return
	}
	id := r.PathValue("id")
	var session *state.Session
	for _, candidate := range s.office.SessionsList(false) {
		if candidate.ID == id {
			copy := candidate
			session = &copy
			break
		}
	}
	if session == nil || session.State != "active" ||
		(session.Client != "codex" && session.Client != "antigravity") ||
		session.Origin != "" || !session.Controllable || session.Main.NeedsYou == nil ||
		session.Main.NeedsYou.Kind != "screen-menu" || session.Main.NeedsYou.ScreenMenu == nil {
		writeJSON(w, http.StatusConflict, control.Result{Reason: "screen-changed"})
		return
	}
	menu := session.Main.NeedsYou.ScreenMenu
	expected := control.ScreenMenu{Kind: menu.Kind, Question: menu.Question}
	for _, option := range menu.Options {
		expected.Options = append(expected.Options, control.ScreenOption{Key: option.Key, Label: option.Label, Shortcut: option.Shortcut, Safe: option.Safe, Selected: option.Selected})
	}
	unlock := s.lockPromptSession(id)
	defer unlock()
	var result control.Result
	if session.Client == "antigravity" {
		result = control.AnswerAgyMenu(r.Context(), id, expected, request.Label)
	} else {
		result = control.AnswerCodexMenu(r.Context(), id, expected, request.Label, control.Request{SessionState: session.Main.State, NeedsYouKind: needsYouKind(session.Main.NeedsYou), LastTurnEndAt: session.Main.LastTurnEndAt})
	}
	if !result.OK {
		writeJSON(w, http.StatusConflict, result)
		return
	}
	s.office.SetScreenMenu(id, nil)
	writeJSON(w, http.StatusOK, result)
}

func needsYouKind(needsYou *state.NeedsYou) string {
	if needsYou == nil {
		return ""
	}
	return needsYou.Kind
}

func (s *Server) registerInterruptWaiter(sessionID string) chan struct{} {
	s.interruptWaitMu.Lock()
	defer s.interruptWaitMu.Unlock()
	if s.interruptWaiters == nil {
		s.interruptWaiters = make(map[string]chan struct{})
	}
	ch := make(chan struct{})
	s.interruptWaiters[sessionID] = ch
	return ch
}

func (s *Server) removeInterruptWaiter(sessionID string, ch chan struct{}) {
	s.interruptWaitMu.Lock()
	if s.interruptWaiters[sessionID] == ch {
		delete(s.interruptWaiters, sessionID)
	}
	s.interruptWaitMu.Unlock()
}

func (s *Server) notifyInterruptClaimed(sessionID string) {
	s.interruptWaitMu.Lock()
	ch := s.interruptWaiters[sessionID]
	if ch != nil {
		close(ch)
		delete(s.interruptWaiters, sessionID)
	}
	s.interruptWaitMu.Unlock()
}

func ownedInterruptSession(session state.Session) bool {
	tool := session.Client
	if tool == "" {
		tool = "claude"
	}
	validTool := tool == "claude" || tool == "codex" || tool == "antigravity"
	if !validTool {
		return false
	}
	id := session.ID
	if session.Origin != "" {
		prefix := session.Origin + "/"
		if !strings.HasPrefix(id, prefix) {
			return false
		}
		id = strings.TrimPrefix(id, prefix)
	}
	if id == "" || strings.Contains(id, "/") {
		return false
	}
	switch tool {
	case "claude":
		return !strings.Contains(id, ":")
	case "codex":
		return strings.HasPrefix(id, "codex:")
	case "antigravity":
		return strings.HasPrefix(id, "antigravity:")
	default:
		return false
	}
}

func (s *Server) handleGetChat(w http.ResponseWriter, r *http.Request) {
	if s.office.ChatDB == nil {
		writeJSON(w, http.StatusOK, map[string]any{"messages": []any{}})
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	recipient := r.URL.Query().Get("recipient")
	transcript := s.tokens != nil && s.tokens.TokenMatches(auth.BearerToken(r))
	msgs, err := s.office.ChatDB.GetMessages(chat.GetMessagesOptions{
		Since:      since,
		Limit:      limit,
		Recipient:  recipient,
		Transcript: transcript,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Database error"})
		return
	}
	if msgs == nil {
		msgs = []chat.Message{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

func clampText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return s
}

func (s *Server) handlePostChat(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	var body struct {
		Sender string `json:"sender"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	sender := clampText(body.Sender, 80)
	text := clampText(body.Text, state.MaxTextLen)
	if sender == "" || text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing sender or text"})
		return
	}

	if strings.HasPrefix(text, "/") {
		cmd := strings.SplitN(text, " ", 2)[0]
		if cmd == "/clear" && (s.tokens == nil || !s.tokens.TokenAuthed(r, rawBody, time.Now().UnixMilli())) {
			s.office.SystemLine(s.office.T("server.system.needsToken", map[string]any{"command": cmd, "script": "agent-office"}))
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "/clear needs the office auth token"})
			return
		}
		if reply := s.handleSlashCommand(cmd); reply != "" {
			if s.office.ChatDB != nil {
				if um, err := s.office.ChatDB.AddMessage(chat.AddMessageOptions{Sender: sender, Text: text}); err == nil && s.hub != nil {
					s.hub.Broadcast(map[string]any{"type": "chat_message", "id": um.ID, "sender": um.Sender, "role": um.Role, "text": um.Text, "timestamp": um.Timestamp})
				}
				s.office.SystemLine(reply)
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
	}

	if mention := chat.ParseMention(text); mention != nil {
		targets := s.office.MentionTargets()
		if res := chat.ResolveMention(targets, mention.Name); res != nil {
			if len(res.Ambiguous) > 0 {
				var parts []string
				for _, a := range res.Ambiguous {
					idPref := a.ID
					if len(idPref) > 8 {
						idPref = idPref[:8]
					}
					parts = append(parts, "@"+idPref+" ("+chat.MentionName(*a)+")")
				}
				s.office.SystemLine(s.office.T("server.system.ambiguous", map[string]any{
					"mention": "@" + mention.Name,
					"count":   len(res.Ambiguous),
					"names":   strings.Join(parts, ", "),
				}))
				writeJSON(w, http.StatusConflict, map[string]string{"error": "ambiguous mention"})
				return
			}
			name := chat.MentionName(*res.Session)
			if s.tokens == nil || !s.tokens.UIAuthed(r) {
				s.office.SystemLine(s.office.T("server.system.notTrusted", map[string]any{"name": name}))
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Queuing a prompt needs the office page on this machine"})
				return
			}
			if !res.Session.Hooked {
				s.office.SystemLine(s.office.T("server.system.noHooks", map[string]any{"name": name, "command": "agent-office install-hooks"}))
				writeJSON(w, http.StatusConflict, map[string]string{"error": "session has no hooks"})
				return
			}
			if s.office.PromptQueue == nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "prompt queue unavailable"})
				return
			}
			added := s.office.PromptQueue.Add(res.Session.ID, mention.Body, sender)
			if !added.OK {
				why := s.office.T("server.system.badId", nil)
				code := http.StatusConflict
				switch added.Reason {
				case "too-long":
					code = http.StatusRequestEntityTooLarge
					why = s.office.T("server.system.tooLong", map[string]any{"length": len([]rune(mention.Body)), "limit": chat.MaxPromptLen})
				case "full":
					code = http.StatusTooManyRequests
					why = s.office.T("server.system.full", map[string]any{"count": chat.MaxQueuedPerSession})
				case "unavailable":
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "prompt queue unavailable"})
					return
				}
				s.office.SystemLine(s.office.T("server.system.notQueued", map[string]any{"name": name, "why": why}))
				writeJSON(w, code, map[string]string{"error": "not queued: " + added.Reason})
				return
			}
			if shown := s.office.TrimPromptText(text); shown != "" && s.office.ChatDB != nil {
				pt := "prompt"
				if row, err := s.office.ChatDB.AddMessage(chat.AddMessageOptions{Sender: sender, Role: "boss", Text: shown, MsgType: &pt}); err == nil && s.hub != nil {
					s.hub.Broadcast(map[string]any{"type": "chat_message", "id": row.ID, "sender": row.Sender, "role": row.Role, "text": row.Text, "timestamp": row.Timestamp, "msg_type": "prompt"})
				}
			}
			when := s.office.T("server.system.whenIdle", nil)
			for _, sess := range s.office.SessionsList(false) {
				if sess.ID == res.Session.ID && sess.Main.State == "working" {
					when = s.office.T("server.system.whenBusy", nil)
					break
				}
			}
			immediateCodex := added.Position == 1 && isOwnedCodexSession(*res.Session)
			immediateAgy := added.Position == 1 && isOwnedAntigravitySession(*res.Session) && res.Session.MainState != "working" && res.Session.Controllable
			if added.Position > 1 {
				s.office.SystemLine(s.office.T("server.system.queuedInLine", map[string]any{"name": name, "position": added.Position, "when": when}))
			} else if !immediateCodex && !immediateAgy {
				s.office.SystemLine(s.office.T("server.system.queued", map[string]any{"name": name, "when": when}))
			}
			if immediateCodex || immediateAgy {
				target := *res.Session
				item := *added.Item
				go s.deliverPrompt(target, item)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true,
				"queued": map[string]any{
					"sessionId": res.Session.ID,
					"id":        added.Item.ID,
					"position":  added.Position,
				},
			})
			return
		} else if s.tokens != nil && s.tokens.UIAuthed(r) {
			unknown := s.unknownMentionLine(mention.Name, targets)
			s.office.SystemLine(unknown)
			writeJSON(w, http.StatusNotFound, map[string]string{"error": unknown})
			return
		}
	}

	if s.office.ChatDB != nil {
		msg, err := s.office.ChatDB.AddMessage(chat.AddMessageOptions{
			Sender: sender,
			Text:   text,
		})
		if err == nil && s.hub != nil {
			s.hub.Broadcast(map[string]any{
				"type":      "chat_message",
				"id":        msg.ID,
				"sender":    msg.Sender,
				"role":      msg.Role,
				"text":      msg.Text,
				"timestamp": msg.Timestamp,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) deliverPrompt(session chat.MentionTarget, item chat.QueuedPrompt) {
	if !isOwnedCodexSession(session) && !isOwnedAntigravitySession(session) {
		return
	}
	unlock := s.lockPromptSession(session.ID)
	defer unlock()
	var main state.SessionMain
	for _, current := range s.office.SessionsList(false) {
		if current.ID == session.ID {
			main = current.Main
			break
		}
	}
	claim := func() (*chat.QueuedPrompt, error) {
		if session.Client == "antigravity" {
			if s.office.PromptQueue == nil {
				return nil, errors.New("prompt queue unavailable")
			}
			return s.office.PromptQueue.Claim(session.ID)
		}
		return s.office.DeliverQueuedPrompt(session.ID)
	}
	claimed, err := claim()
	if err != nil {
		s.office.SystemLine(s.office.T("server.system.promptQueueUnavailable", nil))
		return
	}
	if claimed == nil {
		return // Another delivery path won the atomic claim.
	}
	if claimed.ID != item.ID {
		if _, err := s.office.PromptQueue.Requeue(session.ID, *claimed); err != nil {
			s.office.SystemLine(s.office.T("server.system.promptQueueUnavailable", nil))
		}
		return // A previous delivery worker already claimed this prompt.
	}
	for claimed != nil {
		var result control.Result
		if session.Origin != "" {
			result = s.companion.DeliverPrompt(context.Background(), session.Origin, session.ID, session.Client, claimed.Text, session.LastStatus == "interrupted from the office", main)
		} else if session.Client == "codex" {
			result = control.Deliver(context.Background(), control.Request{SessionID: session.ID, Tool: "codex", Text: claimed.Text, AfterInterrupt: session.LastStatus == "interrupted from the office", SessionState: main.State, NeedsYouKind: needsYouKind(main.NeedsYou), LastTurnEndAt: main.LastTurnEndAt})
		} else {
			result = control.Deliver(context.Background(), control.Request{SessionID: session.ID, Tool: "antigravity", Text: claimed.Text, SessionState: main.State, NeedsYouKind: needsYouKind(main.NeedsYou), LastTurnEndAt: main.LastTurnEndAt})
		}
		if !result.OK {
			if s.office.PromptQueue != nil {
				if _, err := s.office.PromptQueue.Requeue(session.ID, *claimed); err != nil {
					s.office.SystemLine(s.office.T("server.system.promptQueueUnavailable", nil))
				}
			}
			if result.Reason != "not-idle" {
				s.office.SystemLine(s.office.T("server.system.immediateDeliveryFailed", map[string]any{"name": chat.MentionName(session)}))
			}
			return
		}
		if session.Client == "antigravity" {
			s.office.NotePromptDelivered(session.ID, *claimed)
		}
		claimed, err = claim()
		if err != nil {
			s.office.SystemLine(s.office.T("server.system.promptQueueUnavailable", nil))
			return
		}
	}
}

func (s *Server) lockPromptSession(sessionID string) func() {
	s.promptLocksMu.Lock()
	if s.promptLocks == nil {
		s.promptLocks = make(map[string]*sessionPromptLock)
	}
	lock := s.promptLocks[sessionID]
	if lock == nil {
		lock = &sessionPromptLock{}
		s.promptLocks[sessionID] = lock
	}
	lock.refs++
	s.promptLocksMu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		s.promptLocksMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(s.promptLocks, sessionID)
		}
		s.promptLocksMu.Unlock()
	}
}

func isOwnedCodexSession(session chat.MentionTarget) bool {
	if session.Client != "codex" {
		return false
	}
	if session.Origin == "" {
		return strings.HasPrefix(session.ID, "codex:") && !strings.Contains(session.ID, "/")
	}
	prefix := session.Origin + "/"
	return strings.HasPrefix(session.ID, prefix) && !strings.Contains(strings.TrimPrefix(session.ID, prefix), "/")
}

func isOwnedAntigravitySession(session chat.MentionTarget) bool {
	if session.Client != "antigravity" {
		return false
	}
	if session.Origin == "" {
		return strings.HasPrefix(session.ID, "antigravity:") && !strings.Contains(session.ID, "/")
	}
	prefix := session.Origin + "/"
	return strings.HasPrefix(session.ID, prefix) && !strings.Contains(strings.TrimPrefix(session.ID, prefix), "/")
}

func (s *Server) unknownMentionLine(name string, targets []chat.MentionTarget) string {
	set := make(map[string]struct{})
	for _, target := range targets {
		if target.State != "active" {
			continue
		}
		if mention := chat.MentionName(target); mention != "" {
			set[mention] = struct{}{}
		}
	}
	names := make([]string, 0, len(set))
	for mention := range set {
		names = append(names, mention)
	}
	sort.Strings(names)
	available := s.office.T("server.system.noActiveMentions", nil)
	if len(names) > 0 {
		if len(names) > 6 {
			names = append(names[:6], "…")
		}
		for i := range names {
			if names[i] != "…" {
				names[i] = "@" + names[i]
			}
		}
		available = strings.Join(names, ", ")
	}
	return s.office.T("server.system.unknownMention", map[string]any{
		"mention":   "@" + name,
		"available": available,
	})
}

func (s *Server) handleSlashCommand(cmd string) string {
	switch cmd {
	case "/status":
		a, sess := s.office.Counts()
		return "Agents: " + strconv.Itoa(a) + ", Sessions: " + strconv.Itoa(sess)
	case "/incident":
		if s.office.Recap != nil {
			s.office.Recap.Incident("declare")
		}
		if s.hub != nil {
			s.hub.Broadcast(map[string]any{"type": "variant_change", "variant": "incident", "reason": "manual", "timestamp": time.Now().UnixMilli()})
		}
		return "Incident declared"
	case "/all-clear":
		if s.office.Recap != nil {
			s.office.Recap.Incident("resolved")
		}
		if s.hub != nil {
			s.hub.Broadcast(map[string]any{"type": "variant_change", "variant": "none", "reason": "manual", "timestamp": time.Now().UnixMilli()})
		}
		return "All clear"
	case "/clear":
		if s.office.ChatDB != nil {
			_, _ = s.office.ChatDB.Raw().Exec("DELETE FROM messages")
		}
		return "Chat cleared"
	case "/recap":
		if s.office.Recap != nil {
			st := s.office.Recap.Today()
			return "Today: " + strconv.Itoa(st.Sessions) + " sessions, " + strconv.Itoa(st.Deploys) + " deploys"
		}
		return "No recap available"
	case "/help":
		return "/status, /recap, /incident, /all-clear, /clear, /help"
	default:
		return ""
	}
}

func (s *Server) handlePostChatReply(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	var body struct {
		Sender    string  `json:"sender"`
		Role      string  `json:"role"`
		Text      string  `json:"text"`
		Recipient *string `json:"recipient"`
		ReplyTo   *int64  `json:"replyTo"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil || body.Sender == "" || body.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing sender or text"})
		return
	}
	if s.office.ChatDB == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	msg, err := s.office.ChatDB.AddMessage(chat.AddMessageOptions{
		Sender:    body.Sender,
		Role:      body.Role,
		Text:      body.Text,
		ThreadID:  body.ReplyTo,
		Recipient: body.Recipient,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Database error"})
		return
	}
	if s.hub != nil {
		s.hub.Broadcast(map[string]any{
			"type":      "chat_message",
			"id":        msg.ID,
			"sender":    msg.Sender,
			"role":      msg.Role,
			"text":      msg.Text,
			"timestamp": msg.Timestamp,
			"recipient": msg.Recipient,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

func (s *Server) handlePostChatInboxRead(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	var body struct {
		AgentID string   `json:"agentId"`
		Names   []string `json:"names"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	names := body.Names
	if body.AgentID != "" {
		names = append(names, body.AgentID)
	}
	if s.office.ChatDB != nil && len(names) > 0 {
		_ = s.office.ChatDB.MarkInboxRead(names)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePostChatSeen(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	var body struct {
		MessageID int64 `json:"messageId"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil || body.MessageID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "messageId must be a positive integer"})
		return
	}
	if s.office.ChatDB != nil {
		_ = s.office.ChatDB.MarkSeen(body.MessageID)
	}
	if s.hub != nil {
		s.hub.Broadcast(map[string]any{"type": "chat_seen", "messageId": body.MessageID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePostChatReact(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	var body struct {
		MessageID int64  `json:"messageId"`
		Emoji     string `json:"emoji"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil || body.MessageID <= 0 || strings.TrimSpace(body.Emoji) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "messageId must be a positive integer and emoji a non-empty string"})
		return
	}
	var reactions []string
	if s.office.ChatDB != nil {
		reactions, _ = s.office.ChatDB.AddReaction(body.MessageID, body.Emoji)
	}
	if s.hub != nil {
		s.hub.Broadcast(map[string]any{"type": "chat_reaction", "messageId": body.MessageID, "reactions": reactions})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reactions": reactions})
}

func (s *Server) handlePostChatVideoMode(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	s.videoPaused = body.Enabled
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "videoPaused": s.videoPaused})
}

func (s *Server) handlePostChatTyping(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	var body struct {
		Sender string `json:"sender"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil || strings.TrimSpace(body.Sender) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing sender"})
		return
	}
	if s.hub != nil {
		s.hub.Broadcast(map[string]any{"type": "chat_typing", "sender": body.Sender})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) readBody(maxBytes int64, next func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request"})
			return
		}
		if int64(len(body)) > maxBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Request body too large"})
			return
		}
		if ar := s.authenticate(r, body); ar.kind == authClient {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden for client key"})
			return
		}
		next(w, r, body)
	}
}

func (s *Server) requireUi(maxBytes int64, next func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request"})
			return
		}
		if int64(len(body)) > maxBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Request body too large"})
			return
		}
		ar := s.authenticate(r, body)
		if ar.kind == authClient {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden for client key"})
			return
		}
		if s.tokens != nil && ar.kind != authOffice && ar.kind != authUI {
			w.Header().Set("WWW-Authenticate", `Bearer realm="agent-office"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
			return
		}
		next(w, withAuthResult(r, ar), body)
	}
}

func (s *Server) requireToken(maxBytes int64, next func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request"})
			return
		}
		if int64(len(body)) > maxBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Request body too large"})
			return
		}
		ar := s.authenticate(r, body)
		if ar.kind == authClient {
			if !isClientAllowedRoute(r.Method, r.URL.Path) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden for client key"})
				return
			}
			next(w, withAuthResult(r, ar), body)
			return
		}
		if s.tokens != nil && ar.kind != authOffice {
			w.Header().Set("WWW-Authenticate", `Bearer realm="agent-office"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
			return
		}
		next(w, withAuthResult(r, ar), body)
	}
}

func (s *Server) securityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAllowedHost(r.Host) {
			writeJSON(w, http.StatusMisdirectedRequest, map[string]string{"error": "Forbidden host"})
			return
		}

		origin := r.Header.Get("Origin")
		if origin != "" {
			if !s.isAllowedOrigin(origin) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden origin"})
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}

		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		if r.Method == http.MethodGet && !isClientAllowedRoute(r.Method, r.URL.Path) && s.isClientAuthRequest(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden for client key"})
			return
		}

		next.ServeHTTP(w, r)
	})
}

func isAllowedHost(hostHeader string) bool {
	if hostHeader == "" {
		return false
	}
	host := hostHeader
	if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end != -1 {
			host = host[:end+1]
		}
	} else if colon := strings.Index(host, ":"); colon != -1 {
		host = host[:colon]
	}
	host = strings.ToLower(host)
	return host == "127.0.0.1" || host == "localhost" || host == "[::1]"
}

func (s *Server) isAllowedOrigin(rawOrigin string) bool {
	u, err := url.Parse(rawOrigin)
	if err != nil || u.Scheme != "http" {
		return false
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname != "127.0.0.1" && hostname != "localhost" && hostname != "::1" {
		return false
	}
	port := u.Port()
	return port == strconv.Itoa(s.boundPort) || port == strconv.Itoa(s.rt.UIPort) || port == "3333"
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
