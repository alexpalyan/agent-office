package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func (s *Server) authorizeStatePane(w http.ResponseWriter, r *http.Request) bool {
	ar := authFromRequest(r)
	if ar.kind == authOffice || ar.kind == authClient {
		return true
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{"reason": "unauthorized"})
	return false
}

func (s *Server) handlePutPane(w http.ResponseWriter, r *http.Request, body []byte) {
	if !s.authorizeStatePane(w, r) {
		return
	}
	if s.stateDB == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "state-unavailable"})
		return
	}
	var pane statedb.Pane
	if !decodeStrictJSON(body, &pane) || strings.TrimSpace(pane.SessionID) == "" || zentty.ValidatePaneRecord(zentty.PaneRecord{SessionID: pane.SessionID, Tool: pane.Tool, PaneID: pane.PaneID, Token: pane.Token, Socket: pane.Socket, WorklaneID: pane.WorklaneID, CLI: pane.CLI}) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"reason": "bad-pane"})
		return
	}
	// Origin comes solely from the verified signing key; caller-provided values are ignored.
	pane.Origin = authFromRequest(r).clientName
	pane.UpdatedAt = 0
	if err := s.stateDB.PutPane(pane); err != nil {
		if errors.Is(err, statedb.ErrResumeFailed) {
			writeJSON(w, http.StatusConflict, map[string]string{"reason": "resume-failed"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "state-write-failed"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGetPane(w http.ResponseWriter, r *http.Request, _ []byte) {
	if !s.authorizeStatePane(w, r) {
		return
	}
	if s.stateDB == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "state-unavailable"})
		return
	}
	pane, err := s.stateDB.GetPane(authFromRequest(r).clientName, r.PathValue("session"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "not-found"})
		return
	}
	writeJSON(w, http.StatusOK, pane)
}

func (s *Server) handleListPanes(w http.ResponseWriter, r *http.Request, _ []byte) {
	if !s.authorizeStatePane(w, r) {
		return
	}
	if s.stateDB == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "state-unavailable"})
		return
	}
	panes, err := s.stateDB.ListPanes(authFromRequest(r).clientName)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "state-read-failed"})
		return
	}
	paneID, worklaneID := r.URL.Query().Get("paneId"), r.URL.Query().Get("worklaneId")
	filtered := make([]statedb.Pane, 0, len(panes))
	for _, pane := range panes {
		if paneID != "" && pane.PaneID != paneID {
			continue
		}
		if worklaneID != "" && pane.WorklaneID != worklaneID {
			continue
		}
		filtered = append(filtered, pane)
	}
	writeJSON(w, http.StatusOK, map[string]any{"panes": filtered})
}

func (s *Server) handleDeletePane(w http.ResponseWriter, r *http.Request, _ []byte) {
	if !s.authorizeStatePane(w, r) {
		return
	}
	if s.stateDB == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "state-unavailable"})
		return
	}
	origin, sessionID := authFromRequest(r).clientName, r.PathValue("session")
	if err := s.stateDB.EndHiredForSession(origin, sessionID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "hired-end-failed"})
		return
	}
	if err := s.stateDB.DeletePane(origin, sessionID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "state-delete-failed"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
