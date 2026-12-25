package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
)

type authKind int

const (
	authNone authKind = iota
	authOffice
	authUI
	authClient
)

type authResult struct {
	kind       authKind
	clientName string
	clientKey  string
}

type authCtxKey struct{}

func withAuthResult(r *http.Request, ar authResult) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), authCtxKey{}, ar))
}

func authFromRequest(r *http.Request) authResult {
	if v, ok := r.Context().Value(authCtxKey{}).(authResult); ok {
		return v
	}
	return authResult{}
}

func (s *Server) authenticate(r *http.Request, rawBody []byte) authResult {
	nowMs := time.Now().UnixMilli()
	if s.tokens != nil && s.tokens.TokenAuthed(r, rawBody, nowMs) {
		return authResult{kind: authOffice}
	}
	if s.clients != nil {
		if rec, ok := s.clients.AuthedClient(r, rawBody, nowMs); ok {
			return authResult{kind: authClient, clientName: rec.Name, clientKey: rec.Key}
		}
	}
	if s.tokens != nil && s.tokens.UIAuthed(r) {
		return authResult{kind: authUI}
	}
	return authResult{kind: authNone}
}

func (s *Server) isClientAuthRequest(r *http.Request) bool {
	if s.clients == nil {
		return false
	}
	if _, ok := s.clients.AuthedClient(r, nil, time.Now().UnixMilli()); ok {
		return true
	}
	if r.URL.Path == "/ws" {
		if tok := wsTokenFrom(r); tok != "" {
			if _, ok := s.clients.MatchKey(tok); ok {
				return true
			}
		}
	}
	return false
}

func isClientAllowedRoute(method, path string) bool {
	switch method {
	case http.MethodPost:
		return path == "/event" || path == "/status" || path == "/prompt-claim" || path == "/mod-ping" || path == "/state/panes" || path == "/state/launches" || path == "/state/hired" || strings.HasPrefix(path, "/hook/") || strings.HasPrefix(path, "/state/launches/")
	case http.MethodGet:
		return strings.HasPrefix(path, "/permission/") || path == "/companion/ws" || path == "/companion/status" || path == "/state/panes" || strings.HasPrefix(path, "/state/panes/") || strings.HasPrefix(path, "/state/launches/") || path == "/state/hired" || strings.HasPrefix(path, "/state/hired/")
	case http.MethodDelete:
		return strings.HasPrefix(path, "/state/panes/") || strings.HasPrefix(path, "/state/hired/") || strings.HasPrefix(path, "/state/launches/")
	case http.MethodPatch:
		return strings.HasPrefix(path, "/state/hired/")
	default:
		return false
	}
}

func scopeClientSessionID(origin, rawSid string) string {
	if origin == "" || rawSid == "" {
		return rawSid
	}
	return origin + "/" + rawSid
}

func scopeClientEvent(origin string, body map[string]any) {
	if body == nil {
		return
	}
	if origin == "" {
		delete(body, "origin")
		return
	}
	body["origin"] = origin
	for _, k := range []string{"sessionId", "agentId", "subagentId", "parentId", "wakeupAgentId"} {
		if raw, _ := body[k].(string); raw != "" {
			body[k] = scopeClientSessionID(origin, raw)
		}
	}
	if ag, ok := body["agent"].(map[string]any); ok {
		for _, k := range []string{"id", "parentId", "subagentId"} {
			if raw, _ := ag[k].(string); raw != "" {
				ag[k] = scopeClientSessionID(origin, raw)
			}
		}
	}
	if rawAgents, ok := body["agents"].([]any); ok {
		for _, item := range rawAgents {
			if m, ok := item.(map[string]any); ok {
				if raw, _ := m["id"].(string); raw != "" {
					m["id"] = scopeClientSessionID(origin, raw)
				}
			}
		}
	}
}

func (s *Server) proofKey(ar authResult) string {
	if ar.kind == authClient && ar.clientKey != "" {
		return ar.clientKey
	}
	if s.tokens != nil {
		return s.tokens.OfficeToken
	}
	return ""
}

func (s *Server) forbiddenClientKeys() []string {
	if s.tokens == nil {
		return nil
	}
	return []string{s.tokens.OfficeToken, s.tokens.UIToken, s.tokens.ViewerKey, s.tokens.PhoneSecret}
}

func (s *Server) handlePostClientPair(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	if s.clients == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Client store unavailable"})
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	rec, err := s.clients.CreatePairing(body.Name)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrBadClientName):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, auth.ErrClientExists):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"id":        rec.ID,
		"name":      rec.Name,
		"code":      rec.Code,
		"expiresAt": rec.ExpiresAt,
	})
}

func (s *Server) handleGetClientPair(w http.ResponseWriter, r *http.Request, _ []byte) {
	if s.clients == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Client store unavailable"})
		return
	}
	id := r.PathValue("id")
	waitS, _ := strconv.Atoi(r.URL.Query().Get("wait"))
	if waitS < 0 {
		waitS = 0
	}
	if waitS > 30 {
		waitS = 30
	}
	rec, ok := s.clients.WaitPairing(r.Context(), id, time.Duration(waitS)*time.Second)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown pairing"})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handlePostClientJoin(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	if s.clients == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Client store unavailable"})
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	rec, err := s.clients.Join(body.Code, s.forbiddenClientKeys()...)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrPairingExhausted):
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		case errors.Is(err, auth.ErrBadPairingCode):
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		case errors.Is(err, auth.ErrClientExists):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"name": rec.Name,
		"key":  rec.Key,
	})
}

func (s *Server) handleGetClients(w http.ResponseWriter, _ *http.Request, _ []byte) {
	if s.clients == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Client store unavailable"})
		return
	}
	list, err := s.clients.List()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Client store unavailable"})
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, cl := range list {
		item := map[string]any{
			"name":      cl.Name,
			"createdAt": cl.CreatedAt,
		}
		if s.companion != nil {
			st := s.companion.Status(cl.Name)
			item["online"] = st.Online
			if st.LastSeenAt > 0 {
				item["lastSeenAt"] = st.LastSeenAt
			}
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"clients": out,
	})
}

func (s *Server) handlePostClientRevoke(w http.ResponseWriter, _ *http.Request, rawBody []byte) {
	if s.clients == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Client store unavailable"})
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed JSON body"})
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing client name"})
		return
	}
	clients, err := s.clients.List()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Client store unavailable"})
		return
	}
	found := false
	for _, client := range clients {
		if client.Name == name {
			found = true
			break
		}
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown client: " + name})
		return
	}
	if s.office == nil || s.office.Status == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Usage limit store unavailable"})
		return
	}
	usageEvent, err := s.office.Status.RemoveUsageLimitsByOriginChecked(name)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Usage limit store unavailable"})
		return
	}
	revoked, err := s.clients.Revoke(name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if !revoked {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown client: " + name})
		return
	}
	if usageEvent != nil && s.hub != nil {
		s.hub.Broadcast(usageEvent)
	}
	if s.hub != nil {
		s.hub.CloseByClient(name)
	}
	if s.companion != nil {
		s.companion.CloseByClient(name)
	}
	if s.office != nil {
		s.office.ClearRemoteControllableSessions(name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": name})
}
