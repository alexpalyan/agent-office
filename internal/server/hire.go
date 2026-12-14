package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/alexpalyan/agent-office/internal/hire"
)

type HireService interface {
	Options(context.Context) hire.Options
	Start(context.Context, hire.Request) (hire.Started, error)
	Acknowledge(hire.Ready) bool
}

type HireDismisser interface {
	HiredSessions() map[string]bool
	IsOfficeHiredSession(string) bool
	DismissSession(context.Context, string) error
}

func (s *Server) handleGetHireOptions(w http.ResponseWriter, r *http.Request, _ []byte) {
	if s.hire == nil {
		writeJSON(w, http.StatusOK, hire.Options{Reason: "hire-unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, s.hire.Options(r.Context()))
}

func (s *Server) handlePostHire(w http.ResponseWriter, r *http.Request, body []byte) {
	var request hire.Request
	if !decodeStrictJSON(body, &request) || request.Agent == "" || request.Model == "" || request.Role == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"reason": "bad-request"})
		return
	}
	if s.hire == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "hire-unavailable"})
		return
	}
	started, err := s.hire.Start(r.Context(), request)
	if err != nil {
		status := http.StatusBadRequest
		switch err.Error() {
		case "agent-unavailable", "zentty-unavailable", "no-focused-worklane", "ambiguous-focused-worklane":
			status = http.StatusConflict
		case "split-failed", "launch-failed":
			status = http.StatusBadGateway
		case "launch-timeout":
			status = http.StatusGatewayTimeout
		}
		writeJSON(w, status, map[string]string{"reason": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, started)
}

func (s *Server) handlePostHireReady(w http.ResponseWriter, _ *http.Request, body []byte) {
	var ready hire.Ready
	if !decodeStrictJSON(body, &ready) || s.hire == nil || !s.hire.Acknowledge(ready) {
		writeJSON(w, http.StatusConflict, map[string]string{"reason": "unknown-launch"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePostHireDismiss(w http.ResponseWriter, r *http.Request, body []byte) {
	var request struct {
		SessionID string `json:"sessionId"`
	}
	if !decodeStrictJSON(body, &request) || request.SessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"reason": "bad-request"})
		return
	}
	var sessionFound bool
	for _, session := range s.office.SessionsList(false) {
		if session.ID == request.SessionID && session.State == "active" {
			sessionFound = true
			break
		}
	}
	if !sessionFound {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "unknown-session"})
		return
	}
	dismisser, ok := s.hire.(HireDismisser)
	if !ok || !dismisser.IsOfficeHiredSession(request.SessionID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"reason": "not-office-hired"})
		return
	}
	if err := dismisser.DismissSession(r.Context(), request.SessionID); err != nil {
		status := http.StatusBadGateway
		if err.Error() == "agent-busy" {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]string{"reason": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func decodeStrictJSON(data []byte, destination any) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return false
	}
	return true
}
