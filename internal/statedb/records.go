package statedb

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Pane struct {
	Origin     string `json:"origin"`
	SessionID  string `json:"sessionId"`
	Tool       string `json:"tool"`
	PaneID     string `json:"paneId"`
	WorklaneID string `json:"worklaneId"`
	Socket     string `json:"socket"`
	CLI        string `json:"cli"`
	Token      string `json:"token"`
	UpdatedAt  int64  `json:"updatedAt"`
}

func (d *DB) PutPane(v Pane) error {
	_, err := d.PutPaneWithResumeStatus(v)
	return err
}

// PutPaneWithResumeStatus always records pane state. resumeFailed is true only
// when this is the first session binding for a resumed hire and the new
// session does not match the requested one.
func (d *DB) PutPaneWithResumeStatus(v Pane) (bool, error) {
	if v.UpdatedAt == 0 {
		v.UpdatedAt = nowMS()
	}
	tx, e := d.sql.Begin()
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	var agent, expected, currentSession string
	e = tx.QueryRow(`SELECT h.agent,l.resume_session_id,h.session_id FROM hired h JOIN launches l ON l.launch_id=h.launch_id AND l.origin=h.origin WHERE h.origin=? AND h.pane_id=? AND h.ended_at IS NULL`, v.Origin, v.PaneID).Scan(&agent, &expected, &currentSession)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return false, e
	}
	resumeFailed := e == nil && currentSession == "" && expected != "" && !resumeSessionMatches(agent, expected, v.SessionID)
	if _, e = tx.Exec(`INSERT INTO panes(origin,session_id,tool,pane_id,worklane_id,socket,cli,token,updated_at) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(origin,session_id) DO UPDATE SET tool=excluded.tool,pane_id=excluded.pane_id,worklane_id=excluded.worklane_id,socket=excluded.socket,cli=excluded.cli,token=excluded.token,updated_at=excluded.updated_at`, v.Origin, v.SessionID, v.Tool, v.PaneID, v.WorklaneID, v.Socket, v.CLI, v.Token, v.UpdatedAt); e != nil {
		return false, e
	}
	if _, e = tx.Exec(`UPDATE hired SET session_id=?,resume_failed=CASE WHEN ? THEN 1 ELSE resume_failed END WHERE origin=? AND pane_id=? AND ended_at IS NULL`, v.SessionID, resumeFailed, v.Origin, v.PaneID); e != nil {
		return false, e
	}
	if e = tx.Commit(); e != nil {
		return false, e
	}
	return resumeFailed, nil
}

func resumeSessionMatches(agent, expected, actual string) bool {
	prefix := agent
	if agent == "agy" {
		prefix = "antigravity"
	}
	if !strings.Contains(actual, ":") {
		actual = prefix + ":" + actual
	}
	return expected == actual
}
func (d *DB) GetPane(origin, sessionID string) (*Pane, error) {
	var p Pane
	e := d.sql.QueryRow(`SELECT origin,session_id,tool,pane_id,worklane_id,socket,cli,token,updated_at FROM panes WHERE origin=? AND session_id=?`, origin, sessionID).Scan(&p.Origin, &p.SessionID, &p.Tool, &p.PaneID, &p.WorklaneID, &p.Socket, &p.CLI, &p.Token, &p.UpdatedAt)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &p, e
}
func (d *DB) GetPaneForPaneID(origin, paneID string) (*Pane, error) {
	var p Pane
	e := d.sql.QueryRow(`SELECT origin,session_id,tool,pane_id,worklane_id,socket,cli,token,updated_at FROM panes WHERE origin=? AND pane_id=? ORDER BY updated_at DESC LIMIT 1`, origin, paneID).Scan(&p.Origin, &p.SessionID, &p.Tool, &p.PaneID, &p.WorklaneID, &p.Socket, &p.CLI, &p.Token, &p.UpdatedAt)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &p, e
}
func (d *DB) ListPanes(origin string) ([]Pane, error) {
	rows, e := d.sql.Query(`SELECT origin,session_id,tool,pane_id,worklane_id,socket,cli,token,updated_at FROM panes WHERE origin=? ORDER BY updated_at`, origin)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Pane{}
	for rows.Next() {
		var p Pane
		if e = rows.Scan(&p.Origin, &p.SessionID, &p.Tool, &p.PaneID, &p.WorklaneID, &p.Socket, &p.CLI, &p.Token, &p.UpdatedAt); e != nil {
			return nil, e
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func (d *DB) DeletePane(origin, sessionID string) error {
	_, e := d.sql.Exec(`DELETE FROM panes WHERE origin=? AND session_id=?`, origin, sessionID)
	return e
}

type Hired struct {
	PaneID         string `json:"paneId"`
	LaunchID       string `json:"launchId"`
	Agent          string `json:"agent"`
	WorklaneID     string `json:"worklaneId"`
	PID            int    `json:"pid"`
	AgentPID       int    `json:"agentPid"`
	BootTime       int64  `json:"bootTime"`
	CreatedAt      int64  `json:"createdAt"`
	TranscriptPath string `json:"transcriptPath"`
	LastAnswerAt   *int64 `json:"lastAnswerAt,omitempty"`
	DismissingAt   *int64 `json:"dismissingAt,omitempty"`
	Origin         string `json:"origin"`
	SessionID      string `json:"sessionId,omitempty"`
	EndedAt        *int64 `json:"endedAt,omitempty"`
	ResumeFailed   bool   `json:"resumeFailed,omitempty"`
}
type HiredPatch struct {
	TranscriptPath    *string
	LastAnswerAt      *int64
	DismissingAt      *int64
	ClearLastAnswerAt bool
	ClearDismissingAt bool
}

const hiredCols = `pane_id,launch_id,agent,worklane_id,pid,agent_pid,boot_time,created_at,transcript_path,last_answer_at,dismissing_at,origin,session_id,ended_at,resume_failed`

func scanHired(r interface{ Scan(...any) error }) (*Hired, error) {
	var h Hired
	e := r.Scan(&h.PaneID, &h.LaunchID, &h.Agent, &h.WorklaneID, &h.PID, &h.AgentPID, &h.BootTime, &h.CreatedAt, &h.TranscriptPath, &h.LastAnswerAt, &h.DismissingAt, &h.Origin, &h.SessionID, &h.EndedAt, &h.ResumeFailed)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &h, e
}
func (d *DB) PutHired(h Hired) error {
	if h.CreatedAt == 0 {
		h.CreatedAt = nowMS()
	}
	tx, e := d.sql.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var expected string
	e = tx.QueryRow(`SELECT resume_session_id FROM launches WHERE origin=? AND launch_id=?`, h.Origin, h.LaunchID).Scan(&expected)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	resumeFailed := false
	if e == nil && expected != "" {
		var actual string
		e = tx.QueryRow(`SELECT session_id FROM panes WHERE origin=? AND pane_id=? ORDER BY updated_at DESC LIMIT 1`, h.Origin, h.PaneID).Scan(&actual)
		if e == nil && h.SessionID == "" && !resumeSessionMatches(h.Agent, expected, actual) {
			resumeFailed = true
		}
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
	}
	resumeFailed = resumeFailed || h.ResumeFailed
	res, e := tx.Exec(`INSERT INTO hired(`+hiredCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(pane_id) DO UPDATE SET launch_id=excluded.launch_id,agent=excluded.agent,worklane_id=excluded.worklane_id,pid=excluded.pid,agent_pid=excluded.agent_pid,boot_time=excluded.boot_time,created_at=excluded.created_at,transcript_path=excluded.transcript_path,last_answer_at=excluded.last_answer_at,dismissing_at=excluded.dismissing_at,session_id=excluded.session_id,ended_at=NULL,resume_failed=MAX(hired.resume_failed,excluded.resume_failed) WHERE hired.origin=excluded.origin`, h.PaneID, h.LaunchID, h.Agent, h.WorklaneID, h.PID, h.AgentPID, h.BootTime, h.CreatedAt, h.TranscriptPath, h.LastAnswerAt, h.DismissingAt, h.Origin, h.SessionID, h.EndedAt, resumeFailed)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e == nil && n == 0 {
		return ErrConflict
	}
	if e == nil {
		_, e = tx.Exec(`UPDATE hired SET session_id=COALESCE((SELECT session_id FROM panes WHERE panes.origin=hired.origin AND panes.pane_id=hired.pane_id ORDER BY updated_at DESC LIMIT 1),session_id) WHERE pane_id=? AND origin=? AND ended_at IS NULL`, h.PaneID, h.Origin)
	}
	if e != nil {
		return e
	}
	return tx.Commit()
}
func (d *DB) GetHired(paneID string) (*Hired, error) {
	return scanHired(d.sql.QueryRow(`SELECT `+hiredCols+` FROM hired WHERE pane_id=?`, paneID))
}
func (d *DB) GetHiredForOrigin(origin, paneID string) (*Hired, error) {
	return scanHired(d.sql.QueryRow(`SELECT `+hiredCols+` FROM hired WHERE pane_id=? AND origin=? AND ended_at IS NULL`, paneID, origin))
}
func (d *DB) GetRetainedHiredForOrigin(origin, paneID string) (*Hired, error) {
	return scanHired(d.sql.QueryRow(`SELECT `+hiredCols+` FROM hired WHERE pane_id=? AND origin=?`, paneID, origin))
}
func (d *DB) ListHired(origin, worklaneID string) ([]Hired, error) {
	rows, e := d.sql.Query(`SELECT `+hiredCols+` FROM hired WHERE origin=? AND ended_at IS NULL AND (?='' OR worklane_id=?) ORDER BY created_at`, origin, worklaneID, worklaneID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Hired{}
	for rows.Next() {
		h, e := scanHired(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, *h)
	}
	return out, rows.Err()
}
func (d *DB) DeleteHired(paneID string) error {
	_, e := d.sql.Exec(`UPDATE hired SET ended_at=COALESCE(ended_at,?) WHERE pane_id=?`, nowMS(), paneID)
	return e
}
func (d *DB) DeleteHiredForOrigin(origin, paneID string) (bool, error) {
	res, err := d.sql.Exec(`UPDATE hired SET ended_at=COALESCE(ended_at,?) WHERE pane_id=? AND origin=? AND ended_at IS NULL`, nowMS(), paneID, origin)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
func (d *DB) EndHiredForSession(origin, sessionID string) error {
	_, err := d.sql.Exec(`UPDATE hired SET ended_at=COALESCE(ended_at,?) WHERE origin=? AND session_id=? AND ended_at IS NULL`, nowMS(), origin, sessionID)
	return err
}
func (d *DB) UpdateHired(paneID string, expectedAgentPID int, patch HiredPatch) error {
	return d.UpdateHiredForOrigin("", paneID, expectedAgentPID, patch)
}
func (d *DB) UpdateHiredForOrigin(origin, paneID string, expectedAgentPID int, patch HiredPatch) error {
	res, e := d.sql.Exec(`UPDATE hired SET transcript_path=COALESCE(?,transcript_path),last_answer_at=CASE WHEN ? THEN NULL ELSE COALESCE(?,last_answer_at) END,dismissing_at=CASE WHEN ? THEN NULL ELSE COALESCE(?,dismissing_at) END WHERE pane_id=? AND agent_pid=? AND origin=? AND ended_at IS NULL`, patch.TranscriptPath, patch.ClearLastAnswerAt, patch.LastAnswerAt, patch.ClearDismissingAt, patch.DismissingAt, paneID, expectedAgentPID, origin)
	if e != nil {
		return e
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// PruneEndedHired removes retained hire metadata older than the caller's UTC
// cutoff and removes launch rows only when no hired record still references them.
func (d *DB) PruneEndedHired(before int64) (int64, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`DELETE FROM launches WHERE launch_id IN (SELECT launch_id FROM hired WHERE ended_at IS NOT NULL AND ended_at<=? AND launch_id!='') AND launch_id NOT IN (SELECT launch_id FROM hired WHERE ended_at IS NULL AND launch_id!='')`, before); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM hired WHERE ended_at IS NOT NULL AND ended_at<=?`, before)
	if err != nil {
		return 0, err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

type Launch struct {
	LaunchID        string `json:"launchId"`
	Agent           string `json:"agent"`
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	RolePrompt      string `json:"rolePrompt"`
	AgentArgsJSON   string `json:"agentArgsJson"`
	Task            string `json:"task"`
	BinPath         string `json:"binPath"`
	WorklaneID      string `json:"worklaneId"`
	RequestedBy     string `json:"requestedBy"`
	CreatedAt       int64  `json:"createdAt"`
	ReadyPaneID     string `json:"readyPaneId"`
	ReadyAt         *int64 `json:"readyAt,omitempty"`
	State           string `json:"state"`
	Origin          string `json:"origin,omitempty"`
	ClaimedAt       *int64 `json:"claimedAt,omitempty"`
	CWD             string `json:"cwd,omitempty"`
	Title           string `json:"title,omitempty"`
	ResumeSessionID string `json:"resumeSessionId,omitempty"`
	ResumeLatest    bool   `json:"resumeLatest,omitempty"`
}

const launchCols = `launch_id,agent,model,effort,role_prompt,agent_args_json,task,bin_path,worklane_id,requested_by,created_at,ready_pane_id,ready_at,state,origin,claimed_at,cwd,title,resume_session_id,resume_latest`

func scanLaunch(r interface{ Scan(...any) error }) (*Launch, error) {
	var l Launch
	var resumeLatest int
	e := r.Scan(&l.LaunchID, &l.Agent, &l.Model, &l.Effort, &l.RolePrompt, &l.AgentArgsJSON, &l.Task, &l.BinPath, &l.WorklaneID, &l.RequestedBy, &l.CreatedAt, &l.ReadyPaneID, &l.ReadyAt, &l.State, &l.Origin, &l.ClaimedAt, &l.CWD, &l.Title, &l.ResumeSessionID, &resumeLatest)
	l.ResumeLatest = resumeLatest != 0
	if errors.Is(e, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &l, e
}
func (d *DB) PutLaunch(l Launch) error {
	if l.CreatedAt == 0 {
		l.CreatedAt = nowMS()
	}
	if l.AgentArgsJSON == "" {
		l.AgentArgsJSON = "[]"
	}
	if l.State == "" {
		l.State = "pending"
	}
	res, e := d.sql.Exec(`INSERT INTO launches(`+launchCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(launch_id) DO UPDATE SET agent=excluded.agent,model=excluded.model,effort=excluded.effort,role_prompt=excluded.role_prompt,agent_args_json=excluded.agent_args_json,task=excluded.task,bin_path=excluded.bin_path,worklane_id=excluded.worklane_id,requested_by=excluded.requested_by,cwd=excluded.cwd,title=excluded.title,resume_session_id=excluded.resume_session_id,resume_latest=excluded.resume_latest WHERE launches.origin=excluded.origin AND launches.state='pending' AND launches.claimed_at IS NULL`, l.LaunchID, l.Agent, l.Model, l.Effort, l.RolePrompt, l.AgentArgsJSON, l.Task, l.BinPath, l.WorklaneID, l.RequestedBy, l.CreatedAt, l.ReadyPaneID, l.ReadyAt, l.State, l.Origin, l.ClaimedAt, l.CWD, l.Title, l.ResumeSessionID, l.ResumeLatest)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e == nil && n == 0 {
		return ErrConflict
	}
	return e
}
func (d *DB) GetLaunch(id string) (*Launch, error) {
	return scanLaunch(d.sql.QueryRow(`SELECT `+launchCols+` FROM launches WHERE launch_id=?`, id))
}
func (d *DB) GetLaunchForOrigin(origin, id string) (*Launch, error) {
	return scanLaunch(d.sql.QueryRow(`SELECT `+launchCols+` FROM launches WHERE launch_id=? AND origin=?`, id, origin))
}
func (d *DB) ListLaunches(state string) ([]Launch, error) {
	rows, e := d.sql.Query(`SELECT `+launchCols+` FROM launches WHERE (?='' OR state=?) ORDER BY created_at`, state, state)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Launch{}
	for rows.Next() {
		l, e := scanLaunch(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}
func (d *DB) DeleteLaunch(id string) error {
	_, e := d.sql.Exec(`DELETE FROM launches WHERE launch_id=?`, id)
	return e
}
func (d *DB) DeleteLaunchForOrigin(origin, id string) (bool, error) {
	res, err := d.sql.Exec(`DELETE FROM launches WHERE launch_id=? AND origin=?`, id, origin)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
func (d *DB) TransitionLaunch(id, state, paneID string) (bool, error) {
	return d.TransitionLaunchForOrigin("", id, state, paneID)
}
func (d *DB) TransitionLaunchForOrigin(origin, id, state, paneID string) (bool, error) {
	if state != "ready" && state != "failed" && state != "expired" {
		return false, fmt.Errorf("invalid launch state %q", state)
	}
	var ready any
	if state == "ready" {
		ready = nowMS()
	}
	res, e := d.sql.Exec(`UPDATE launches SET state=?,ready_pane_id=?,ready_at=? WHERE launch_id=? AND origin=? AND state='pending'`, state, paneID, ready, id, origin)
	if e != nil {
		return false, e
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ClaimLaunch atomically returns a pending launch to exactly one caller.
func (d *DB) ClaimLaunch(origin, id string, now time.Time, ttl time.Duration) (*Launch, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	launch, err := scanLaunch(tx.QueryRow(`SELECT `+launchCols+` FROM launches WHERE launch_id=? AND origin=?`, id, origin))
	if err != nil {
		return nil, err
	}
	if launch.State != "pending" || launch.ClaimedAt != nil {
		return nil, ErrConflict
	}
	if ttl > 0 && (now.UnixMilli() < launch.CreatedAt || now.Sub(time.UnixMilli(launch.CreatedAt)) > ttl) {
		_, err = tx.Exec(`UPDATE launches SET state='expired' WHERE launch_id=? AND origin=? AND state='pending' AND claimed_at IS NULL`, id, origin)
		if err != nil {
			return nil, err
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		return nil, ErrExpired
	}
	claimedAt := now.UTC().UnixMilli()
	res, err := tx.Exec(`UPDATE launches SET claimed_at=? WHERE launch_id=? AND origin=? AND state='pending' AND claimed_at IS NULL`, claimedAt, id, origin)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, ErrConflict
	}
	launch.ClaimedAt = &claimedAt
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return launch, nil
}

type Prompt struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
	FromWho   string `json:"fromWho"`
	CreatedAt int64  `json:"createdAt"`
	ClaimedAt *int64 `json:"claimedAt,omitempty"`
}

func (d *DB) PutPrompt(p Prompt) error {
	if p.CreatedAt == 0 {
		p.CreatedAt = nowMS()
	}
	_, e := d.sql.Exec(`INSERT INTO prompt_queue VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET session_id=excluded.session_id,text=excluded.text,from_who=excluded.from_who,created_at=excluded.created_at`, p.ID, p.SessionID, p.Text, p.FromWho, p.CreatedAt, p.ClaimedAt)
	return e
}

var ErrPromptQueueFull = errors.New("prompt queue full")

// AddPrompt inserts one unclaimed prompt only when the session has room.
// The count and insert share a transaction so concurrent writers cannot pass
// the capacity check independently.
func (d *DB) AddPrompt(p Prompt, max int, cutoff int64) (int, error) {
	if p.CreatedAt == 0 {
		p.CreatedAt = nowMS()
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var count int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM prompt_queue WHERE session_id=? AND claimed_at IS NULL AND created_at>?`, p.SessionID, cutoff).Scan(&count); err != nil {
		return 0, err
	}
	if count >= max {
		return 0, ErrPromptQueueFull
	}
	if _, err = tx.Exec(`INSERT INTO prompt_queue(id,session_id,text,from_who,created_at,claimed_at) VALUES(?,?,?,?,?,NULL)`, p.ID, p.SessionID, p.Text, p.FromWho, p.CreatedAt); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count + 1, nil
}

func scanPrompt(r interface{ Scan(...any) error }) (*Prompt, error) {
	var p Prompt
	e := r.Scan(&p.ID, &p.SessionID, &p.Text, &p.FromWho, &p.CreatedAt, &p.ClaimedAt)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &p, e
}
func (d *DB) GetPrompt(id string) (*Prompt, error) {
	return scanPrompt(d.sql.QueryRow(`SELECT id,session_id,text,from_who,created_at,claimed_at FROM prompt_queue WHERE id=?`, id))
}
func (d *DB) ListPrompts(sessionID string) ([]Prompt, error) {
	rows, e := d.sql.Query(`SELECT id,session_id,text,from_who,created_at,claimed_at FROM prompt_queue WHERE (?='' OR session_id=?) AND claimed_at IS NULL ORDER BY created_at,rowid`, sessionID, sessionID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Prompt{}
	for rows.Next() {
		p, e := scanPrompt(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}
func (d *DB) DeletePrompt(id string) error {
	_, e := d.sql.Exec(`DELETE FROM prompt_queue WHERE id=?`, id)
	return e
}

// RequeuePrompt makes a claimed prompt available again without changing its
// ID or created_at, preserving its original place ahead of later prompts.
func (d *DB) RequeuePrompt(p Prompt) (bool, error) {
	res, err := d.sql.Exec(`UPDATE prompt_queue SET claimed_at=NULL WHERE id=? AND session_id=? AND claimed_at IS NOT NULL`, p.ID, p.SessionID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, err
	} else if n == 1 {
		return true, nil
	}
	var exists int
	err = d.sql.QueryRow(`SELECT COUNT(*) FROM prompt_queue WHERE id=? AND session_id=? AND claimed_at IS NULL`, p.ID, p.SessionID).Scan(&exists)
	return exists == 1, err
}

func (d *DB) DropPrompts(sessionID string) (int, error) {
	res, err := d.sql.Exec(`DELETE FROM prompt_queue WHERE session_id=?`, sessionID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// PrunePrompts deletes records older than cutoff. It returns expired pending
// prompts for notification; previously claimed rows are removed silently.
func (d *DB) PrunePrompts(cutoff int64, sessionID string) ([]Prompt, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id,session_id,text,from_who,created_at,claimed_at FROM prompt_queue WHERE (?='' OR session_id=?) AND claimed_at IS NULL AND created_at<=? ORDER BY created_at,rowid`, sessionID, sessionID, cutoff)
	if err != nil {
		return nil, err
	}
	var expired []Prompt
	for rows.Next() {
		p, scanErr := scanPrompt(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		expired = append(expired, *p)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`DELETE FROM prompt_queue WHERE (?='' OR session_id=?) AND created_at<=?`, sessionID, sessionID, cutoff); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return expired, nil
}

func (d *DB) Claim(sessionID string) (*Prompt, error) {
	tx, e := d.sql.Begin()
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	p, e := scanPrompt(tx.QueryRow(`SELECT id,session_id,text,from_who,created_at,claimed_at FROM prompt_queue WHERE session_id=? AND claimed_at IS NULL ORDER BY created_at,rowid LIMIT 1`, sessionID))
	if e != nil {
		return nil, e
	}
	at := time.Now().UTC().UnixMilli()
	res, e := tx.Exec(`UPDATE prompt_queue SET claimed_at=? WHERE id=? AND claimed_at IS NULL`, at, p.ID)
	if e != nil {
		return nil, e
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return nil, ErrConflict
	}
	p.ClaimedAt = &at
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return p, nil
}

// ClaimPromptAndInterrupt reads both pending work kinds in one query. The
// empty path commits no writes; when work exists, the selected prompt and
// interrupt are consumed atomically.
func (d *DB) ClaimPromptAndInterrupt(sessionID string, cutoff int64) (bool, *Prompt, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return false, nil, err
	}
	defer tx.Rollback()
	var hasInterrupt int
	var promptID sql.NullString
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM interrupts WHERE session_id=?),(SELECT id FROM prompt_queue WHERE session_id=? AND claimed_at IS NULL AND created_at>? ORDER BY created_at,rowid LIMIT 1)`, sessionID, sessionID, cutoff).Scan(&hasInterrupt, &promptID); err != nil {
		return false, nil, err
	}
	if hasInterrupt == 0 && !promptID.Valid {
		return false, nil, nil
	}
	interrupt := hasInterrupt != 0
	if interrupt {
		if _, err = tx.Exec(`DELETE FROM interrupts WHERE session_id=?`, sessionID); err != nil {
			return false, nil, err
		}
	}
	var prompt *Prompt
	if promptID.Valid {
		prompt, err = scanPrompt(tx.QueryRow(`SELECT id,session_id,text,from_who,created_at,claimed_at FROM prompt_queue WHERE id=? AND claimed_at IS NULL`, promptID.String))
		if err != nil {
			return false, nil, err
		}
		claimedAt := nowMS()
		res, execErr := tx.Exec(`UPDATE prompt_queue SET claimed_at=? WHERE id=? AND claimed_at IS NULL`, claimedAt, prompt.ID)
		if execErr != nil {
			return false, nil, execErr
		}
		if n, rowsErr := res.RowsAffected(); rowsErr != nil {
			return false, nil, rowsErr
		} else if n != 1 {
			return false, nil, ErrConflict
		}
		prompt.ClaimedAt = &claimedAt
	}
	if err = tx.Commit(); err != nil {
		return false, nil, err
	}
	return interrupt, prompt, nil
}

type Interrupt struct {
	SessionID string `json:"sessionId"`
	CreatedAt int64  `json:"createdAt"`
}

func (d *DB) PutInterrupt(v Interrupt) error {
	if v.CreatedAt == 0 {
		v.CreatedAt = nowMS()
	}
	_, e := d.sql.Exec(`INSERT INTO interrupts VALUES(?,?) ON CONFLICT(session_id) DO UPDATE SET created_at=excluded.created_at`, v.SessionID, v.CreatedAt)
	return e
}
func (d *DB) GetInterrupt(id string) (*Interrupt, error) {
	var v Interrupt
	e := d.sql.QueryRow(`SELECT session_id,created_at FROM interrupts WHERE session_id=?`, id).Scan(&v.SessionID, &v.CreatedAt)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &v, e
}
func (d *DB) ListInterrupts() ([]Interrupt, error) {
	rows, e := d.sql.Query(`SELECT session_id,created_at FROM interrupts ORDER BY created_at`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Interrupt{}
	for rows.Next() {
		var v Interrupt
		if e = rows.Scan(&v.SessionID, &v.CreatedAt); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (d *DB) DeleteInterrupt(id string) error {
	_, e := d.sql.Exec(`DELETE FROM interrupts WHERE session_id=?`, id)
	return e
}

// ClaimInterrupt atomically consumes an interrupt marker from the database.
func (d *DB) ClaimInterrupt(sessionID string) (bool, error) {
	res, err := d.sql.Exec(`DELETE FROM interrupts WHERE session_id=?`, sessionID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (d *DB) ClearInterrupts() error {
	_, err := d.sql.Exec(`DELETE FROM interrupts`)
	return err
}

type Client struct {
	Name      string `json:"name"`
	Key       string `json:"key"`
	CreatedAt int64  `json:"createdAt"`
}

func (d *DB) PutClient(v Client) error {
	if v.CreatedAt == 0 {
		v.CreatedAt = nowMS()
	}
	_, e := d.sql.Exec(`INSERT INTO clients(name,key,created_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET key=excluded.key,created_at=excluded.created_at`, v.Name, v.Key, v.CreatedAt)
	return e
}
func (d *DB) GetClient(name string) (*Client, error) {
	var v Client
	e := d.sql.QueryRow(`SELECT name,key,created_at FROM clients WHERE name=?`, name).Scan(&v.Name, &v.Key, &v.CreatedAt)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &v, e
}
func (d *DB) ListClients() ([]Client, error) {
	rows, e := d.sql.Query(`SELECT name,key,created_at FROM clients ORDER BY created_at`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Client{}
	for rows.Next() {
		var v Client
		if e = rows.Scan(&v.Name, &v.Key, &v.CreatedAt); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (d *DB) DeleteClient(name string) error {
	_, e := d.sql.Exec(`DELETE FROM clients WHERE name=?`, name)
	return e
}

type UsageLimit struct {
	Origin           string   `json:"origin,omitempty"`
	Agent            string   `json:"agent"`
	Family           string   `json:"family"`
	FiveHour         *float64 `json:"fiveHour,omitempty"`
	FiveHourResetsAt *float64 `json:"fiveHourResetsAt,omitempty"`
	SevenDay         *float64 `json:"sevenDay,omitempty"`
	SevenDayResetsAt *float64 `json:"sevenDayResetsAt,omitempty"`
	UpdatedAt        int64    `json:"updatedAt"`
}

func (d *DB) PutUsageLimit(v UsageLimit) error {
	if v.UpdatedAt == 0 {
		v.UpdatedAt = nowMS()
	}
	_, err := d.sql.Exec(`INSERT INTO usage_limits(origin,agent,family,five_hour,five_hour_resets_at,seven_day,seven_day_resets_at,updated_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(origin,agent,family) DO UPDATE SET five_hour=excluded.five_hour,five_hour_resets_at=excluded.five_hour_resets_at,seven_day=excluded.seven_day,seven_day_resets_at=excluded.seven_day_resets_at,updated_at=excluded.updated_at`, v.Origin, v.Agent, v.Family, v.FiveHour, v.FiveHourResetsAt, v.SevenDay, v.SevenDayResetsAt, v.UpdatedAt)
	return err
}

func (d *DB) ListUsageLimits(origin string) ([]UsageLimit, error) {
	rows, err := d.sql.Query(`SELECT origin,agent,family,five_hour,five_hour_resets_at,seven_day,seven_day_resets_at,updated_at FROM usage_limits WHERE origin=? ORDER BY agent,family`, origin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	limits := []UsageLimit{}
	for rows.Next() {
		var v UsageLimit
		if err := rows.Scan(&v.Origin, &v.Agent, &v.Family, &v.FiveHour, &v.FiveHourResetsAt, &v.SevenDay, &v.SevenDayResetsAt, &v.UpdatedAt); err != nil {
			return nil, err
		}
		limits = append(limits, v)
	}
	return limits, rows.Err()
}

func (d *DB) ListAllUsageLimits() ([]UsageLimit, error) {
	rows, err := d.sql.Query(`SELECT origin,agent,family,five_hour,five_hour_resets_at,seven_day,seven_day_resets_at,updated_at FROM usage_limits ORDER BY origin,agent,family`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	limits := []UsageLimit{}
	for rows.Next() {
		var v UsageLimit
		if err := rows.Scan(&v.Origin, &v.Agent, &v.Family, &v.FiveHour, &v.FiveHourResetsAt, &v.SevenDay, &v.SevenDayResetsAt, &v.UpdatedAt); err != nil {
			return nil, err
		}
		limits = append(limits, v)
	}
	return limits, rows.Err()
}

func (d *DB) DeleteUsageLimits(origin string) error {
	_, err := d.sql.Exec(`DELETE FROM usage_limits WHERE origin=?`, origin)
	return err
}

// MarshalAgentArgsJSON validates or encodes launch arguments for callers.
func MarshalAgentArgsJSON(v any) (string, error) { b, e := json.Marshal(v); return string(b), e }
