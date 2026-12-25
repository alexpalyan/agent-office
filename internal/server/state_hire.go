package server

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/statedb"
)

const stateLaunchTTL = 2 * time.Minute

var hiredPaneIDPattern = regexp.MustCompile(`^pn_[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
var hiredWorklaneIDPattern = regexp.MustCompile(`^wl_[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
var stateLaunchIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func validStateAgent(agent string) bool {
	switch agent {
	case "claude", "codex", "gemini", "agy":
		return true
	}
	return false
}

func (s *Server) stateOrigin(w http.ResponseWriter, r *http.Request) (string, bool) {
	ar := authFromRequest(r)
	if ar.kind != authOffice && ar.kind != authClient {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"reason": "unauthorized"})
		return "", false
	}
	return ar.clientName, true
}

func (s *Server) stateDBReady(w http.ResponseWriter) bool {
	if s.stateDB != nil {
		return true
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "state-unavailable"})
	return false
}

func (s *Server) handleCreateLaunch(w http.ResponseWriter, r *http.Request, body []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	var launch statedb.Launch
	if !decodeStrictJSON(body, &launch) || !stateLaunchIDPattern.MatchString(launch.LaunchID) || !validStateAgent(launch.Agent) || launch.Model == "" || strings.TrimSpace(launch.RolePrompt) == "" || !hiredWorklaneIDPattern.MatchString(launch.WorklaneID) || !hiredPaneIDPattern.MatchString(launch.RequestedBy) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"reason": "bad-launch"})
		return
	}
	if launch.State != "" && launch.State != "pending" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"reason": "bad-launch-state"})
		return
	}
	if _, err := s.stateDB.GetHiredForOrigin(origin, launch.RequestedBy); err == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"reason": "hired-cannot-hire"})
		return
	} else if !errors.Is(err, statedb.ErrNotFound) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "hired-read-failed"})
		return
	}
	launch.Origin, launch.State, launch.ClaimedAt = origin, "pending", nil
	launch.ReadyAt, launch.ReadyPaneID = nil, ""
	launch.CreatedAt = time.Now().UTC().UnixMilli()
	if err := s.stateDB.PutLaunch(launch); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"reason": "launch-exists"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleClaimLaunch(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	launch, err := s.stateDB.ClaimLaunch(origin, r.PathValue("id"), time.Now().UTC(), stateLaunchTTL)
	if errors.Is(err, statedb.ErrExpired) {
		writeJSON(w, http.StatusGone, map[string]string{"reason": "launch-expired"})
		return
	}
	if errors.Is(err, statedb.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "unknown-launch"})
		return
	}
	if errors.Is(err, statedb.ErrConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"reason": "launch-already-claimed"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "launch-read-failed"})
		return
	}
	writeJSON(w, http.StatusOK, launch)
}

func (s *Server) handleReadyLaunch(w http.ResponseWriter, r *http.Request, body []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	var request struct {
		PaneID string `json:"paneId"`
	}
	if !decodeStrictJSON(body, &request) || !hiredPaneIDPattern.MatchString(request.PaneID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"reason": "bad-pane"})
		return
	}
	launch, err := s.stateDB.GetLaunchForOrigin(origin, r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "unknown-launch"})
		return
	}
	if launch.ClaimedAt == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"reason": "launch-not-claimed"})
		return
	}
	updated, err := s.stateDB.TransitionLaunchForOrigin(origin, launch.LaunchID, "ready", request.PaneID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "launch-update-failed"})
		return
	}
	if !updated {
		writeJSON(w, http.StatusConflict, map[string]string{"reason": "launch-not-pending"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleFailLaunch(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	updated, err := s.stateDB.TransitionLaunchForOrigin(origin, r.PathValue("id"), "failed", "")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "launch-update-failed"})
		return
	}
	if !updated {
		writeJSON(w, http.StatusConflict, map[string]string{"reason": "launch-not-pending"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLaunchStatus(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	launch, err := s.stateDB.GetLaunchForOrigin(origin, r.PathValue("id"))
	if errors.Is(err, statedb.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "unknown-launch"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "launch-read-failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"state": launch.State, "readyPaneId": launch.ReadyPaneID,
		"resumeSessionId": launch.ResumeSessionID, "resumeLatest": launch.ResumeLatest,
	})
}

func (s *Server) handleDeleteLaunch(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	deleted, err := s.stateDB.DeleteLaunchForOrigin(origin, r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "launch-delete-failed"})
		return
	}
	if !deleted {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "unknown-launch"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePutHired(w http.ResponseWriter, r *http.Request, body []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	var record statedb.Hired
	if !decodeStrictJSON(body, &record) || !hiredPaneIDPattern.MatchString(record.PaneID) || !stateLaunchIDPattern.MatchString(record.LaunchID) || !validStateAgent(record.Agent) || !hiredWorklaneIDPattern.MatchString(record.WorklaneID) || record.AgentPID <= 1 || record.PID <= 1 || record.CreatedAt <= 0 || record.BootTime <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"reason": "bad-hired-record"})
		return
	}
	record.Origin = origin
	if record.LaunchID != "" {
		launch, err := s.stateDB.GetLaunchForOrigin(origin, record.LaunchID)
		if err != nil || launch.ClaimedAt == nil || launch.Agent != record.Agent || launch.WorklaneID != record.WorklaneID || launch.State != "pending" && launch.State != "ready" || launch.State == "ready" && launch.ReadyPaneID != record.PaneID {
			writeJSON(w, http.StatusConflict, map[string]string{"reason": "launch-not-ready"})
			return
		}
	}
	if err := s.stateDB.PutHired(record); err != nil {
		status, reason := http.StatusInternalServerError, "hired-write-failed"
		if errors.Is(err, statedb.ErrConflict) {
			status, reason = http.StatusConflict, "hired-conflict"
		}
		writeJSON(w, status, map[string]string{"reason": reason})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGetHired(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	record, err := s.stateDB.GetHiredForOrigin(origin, r.PathValue("pane"))
	if errors.Is(err, statedb.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "not-hired"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "hired-read-failed"})
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (s *Server) handleGetHiredRuntime(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	record, err := s.stateDB.GetHiredForOrigin(origin, r.PathValue("pane"))
	if errors.Is(err, statedb.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "not-hired"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "hired-read-failed"})
		return
	}
	var sessionState any
	if s.office != nil && record.SessionID != "" {
		for _, session := range s.office.SessionsList(false) {
			if session.ID != record.SessionID || session.Origin != origin {
				continue
			}
			sessionState = map[string]any{
				"state":             session.Main.State,
				"lastStatus":        session.Main.LastStatus,
				"lastPromptAt":      session.Main.LastPromptAt,
				"lastInterruptedAt": session.Main.LastInterruptedAt,
			}
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hired": record, "session": sessionState})
}

func (s *Server) handleGetHiredForRehire(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	record, err := s.stateDB.GetRetainedHiredForOrigin(origin, r.PathValue("pane"))
	if errors.Is(err, statedb.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "unknown-pane"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "hired-read-failed"})
		return
	}
	launch, err := s.stateDB.GetLaunchForOrigin(origin, record.LaunchID)
	if err != nil || record.LaunchID == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "unknown-pane"})
		return
	}
	// The original task belongs to the first launch claim only. Rehire needs
	// launch configuration and the prior session, but never returns that task.
	launch.Task = ""
	writeJSON(w, http.StatusOK, map[string]any{"hired": record, "launch": launch})
}

func (s *Server) handleListHired(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	records, err := s.stateDB.ListHired(origin, r.URL.Query().Get("worklaneId"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "hired-read-failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hired": records})
}

func (s *Server) handlePatchHired(w http.ResponseWriter, r *http.Request, body []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	var request struct {
		ExpectedAgentPID  int     `json:"expectedAgentPid"`
		TranscriptPath    *string `json:"transcriptPath"`
		LastAnswerAt      *int64  `json:"lastAnswerAt"`
		DismissingAt      *int64  `json:"dismissingAt"`
		ClearLastAnswerAt bool    `json:"clearLastAnswerAt"`
		ClearDismissingAt bool    `json:"clearDismissingAt"`
	}
	if !decodeStrictJSON(body, &request) || request.ExpectedAgentPID <= 1 || request.TranscriptPath == nil && request.LastAnswerAt == nil && request.DismissingAt == nil && !request.ClearLastAnswerAt && !request.ClearDismissingAt {
		writeJSON(w, http.StatusBadRequest, map[string]string{"reason": "bad-hired-patch"})
		return
	}
	patch := statedb.HiredPatch{TranscriptPath: request.TranscriptPath, LastAnswerAt: request.LastAnswerAt, DismissingAt: request.DismissingAt, ClearLastAnswerAt: request.ClearLastAnswerAt, ClearDismissingAt: request.ClearDismissingAt}
	err := s.stateDB.UpdateHiredForOrigin(origin, r.PathValue("pane"), request.ExpectedAgentPID, patch)
	if errors.Is(err, statedb.ErrConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"reason": "hired-conflict"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "hired-update-failed"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteHired(w http.ResponseWriter, r *http.Request, _ []byte) {
	origin, ok := s.stateOrigin(w, r)
	if !ok || !s.stateDBReady(w) {
		return
	}
	deleted, err := s.stateDB.DeleteHiredForOrigin(origin, r.PathValue("pane"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"reason": "hired-delete-failed"})
		return
	}
	if !deleted {
		writeJSON(w, http.StatusNotFound, map[string]string{"reason": "not-hired"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
