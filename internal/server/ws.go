package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/coder/websocket"
)

const (
	wsTokenPrefix    = "agent-office.token."
	maxInteractBytes = 256
	interactionGap   = 1 * time.Second
)

var sharedInteractions = map[string]bool{
	"plant-1":           true,
	"plant-2":           true,
	"plant-3":           true,
	"plant-4":           true,
	"plant-5":           true,
	"coffee":            true,
	"filing-1":          true,
	"printer-1":         true,
	"whiteboard":        true,
	"fire-extinguisher": true,
	"water-cooler":      true,
	"bell":              true,
	"kanban-board":      true,
	"ship-it-poster":    true,
	"tv-monitor":        true,
}

type wsClient struct {
	conn       *websocket.Conn
	trusted    bool
	clientName string
	send       chan []byte
}

// Hub manages active /ws connections and broadcasts events with read-only redaction.
type Hub struct {
	mu      sync.Mutex
	clients map[*wsClient]struct{}
}

// NewHub creates a WebSocket Hub.
func NewHub() *Hub {
	return &Hub{
		clients: make(map[*wsClient]struct{}),
	}
}

// Count returns the number of connected WebSocket clients.
func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// CloseByClient immediately closes all WebSocket connections belonging to clientName.
func (h *Hub) CloseByClient(clientName string) int {
	if clientName == "" {
		return 0
	}
	h.mu.Lock()
	var targets []*wsClient
	for c := range h.clients {
		if c.clientName == clientName {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()

	for _, c := range targets {
		_ = c.conn.Close(websocket.StatusPolicyViolation, "client revoked")
	}
	return len(targets)
}

// Broadcast sends payload to all connected clients, redacting for untrusted ones.
func (h *Hub) Broadcast(payload any) {
	if payload == nil {
		return
	}
	full, err := json.Marshal(payload)
	if err != nil {
		return
	}

	var redacted []byte
	redactedBuilt := false

	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()

	for _, c := range clients {
		msg := full
		if !c.trusted {
			if !redactedBuilt {
				redactedBuilt = true
				if r := state.RedactForReadOnly(payload); r != nil {
					if b, err := json.Marshal(r); err == nil {
						redacted = b
					}
				}
			}
			if redacted == nil {
				continue
			}
			msg = redacted
		}
		select {
		case c.send <- msg:
		default:
			// Drop slow consumer rather than blocking the office event pipeline.
		}
	}
}

// BroadcastTrusted sends an event only to authenticated owner UI clients.
// Worklane titles can contain project names and are not published to
// read-only clients.
func (h *Hub) BroadcastTrusted(payload any) {
	if payload == nil {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for client := range h.clients {
		if client.trusted {
			clients = append(clients, client)
		}
	}
	h.mu.Unlock()
	for _, client := range clients {
		select {
		case client.send <- data:
		default:
		}
	}
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if !isAllowedHost(r.Host) {
		http.Error(w, "Forbidden host", http.StatusMisdirectedRequest)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && !s.isAllowedOrigin(origin) {
		http.Error(w, "Forbidden origin", http.StatusForbidden)
		return
	}

	if s.isClientAuthRequest(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	trusted := false
	if s.tokens != nil {
		trusted = s.tokens.TokenMatches(wsTokenFrom(r))
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{"agent-office"},
		InsecureSkipVerify: true, // Origin validated above against loopback allowlist.
	})
	if err != nil {
		return
	}

	client := &wsClient{
		conn:    conn,
		trusted: trusted,
		send:    make(chan []byte, 64),
	}

	s.hub.mu.Lock()
	s.hub.clients[client] = struct{}{}
	s.hub.mu.Unlock()

	defer func() {
		s.hub.mu.Lock()
		delete(s.hub.clients, client)
		s.hub.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// Send initial auth + snapshot frames.
	authFrame, _ := json.Marshal(map[string]any{"type": "auth", "trusted": trusted})
	_ = conn.Write(ctx, websocket.MessageText, authFrame)

	if s.office != nil {
		uiTok := ""
		if trusted && s.tokens != nil {
			uiTok = s.tokens.UIToken
		}
		snapshot := s.office.BuildSnapshot(trusted, uiTok)
		if trusted && s.worklanes != nil {
			snapshot["worklanes"] = s.worklanes.Snapshot()
		}
		snapFrame, _ := json.Marshal(snapshot)
		_ = conn.Write(ctx, websocket.MessageText, snapFrame)
	}

	// Writer goroutine.
	go func() {
		for {
			select {
			case msg := <-client.send:
				writeCtx, wCancel := context.WithTimeout(ctx, 5*time.Second)
				err := conn.Write(writeCtx, websocket.MessageText, msg)
				wCancel()
				if err != nil {
					cancel()
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	// Reader loop: only accepts shared furniture interactions.
	var lastInteract time.Time
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if len(data) > maxInteractBytes {
			continue
		}
		var msg struct {
			Type string `json:"type"`
			Item string `json:"item"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if msg.Type != "interact" || !sharedInteractions[msg.Item] {
			continue
		}
		now := time.Now()
		if !lastInteract.IsZero() && now.Sub(lastInteract) < interactionGap {
			continue
		}
		lastInteract = now
		s.hub.Broadcast(map[string]any{
			"type":      "office_interaction",
			"item":      msg.Item,
			"by":        "office",
			"timestamp": now.UnixMilli(),
		})
	}
}

func wsTokenFrom(r *http.Request) string {
	header := r.Header.Get("Sec-WebSocket-Protocol")
	if header == "" {
		return ""
	}
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(part)
		if strings.HasPrefix(p, wsTokenPrefix) {
			return strings.TrimPrefix(p, wsTokenPrefix)
		}
	}
	return ""
}
