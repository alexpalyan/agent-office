package state

import (
	"database/sql"
	"fmt"
	"math"
	"regexp"
	"sync"
	"time"
)

const (
	KeepKeysDays    = 7
	IncidentQuietMs = 10 * 60_000
)

var datePattern = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})$`)

var countColumns = map[string]bool{
	"sessions":         true,
	"agents_spawned":   true,
	"agents_completed": true,
	"tasks_completed":  true,
	"deploys":          true,
	"builds_failed":    true,
	"tests_failed":     true,
	"pushes":           true,
	"incidents":        true,
}

// RecapStats mirrors GET /recap.
type RecapStats struct {
	Date            string  `json:"date"`
	Sessions        int     `json:"sessions"`
	AgentsSpawned   int     `json:"agentsSpawned"`
	AgentsCompleted int     `json:"agentsCompleted"`
	TasksCompleted  int     `json:"tasksCompleted"`
	Deploys         int     `json:"deploys"`
	BuildsFailed    int     `json:"buildsFailed"`
	TestsFailed     int     `json:"testsFailed"`
	Pushes          int     `json:"pushes"`
	Incidents       int     `json:"incidents"`
	CostUSD         float64 `json:"costUsd"`
	Today           bool    `json:"today"`
}

// Recap tracks per-day counters in chat.db.
type Recap struct {
	mu           sync.Mutex
	db           *sql.DB
	now          func() time.Time
	incidentOpen bool
	lastFailure  int64
}

// NewRecap initializes recap tables on db (usually chat.db).
func NewRecap(db *sql.DB, nowFn ...func() time.Time) (*Recap, error) {
	now := time.Now
	if len(nowFn) > 0 && nowFn[0] != nil {
		now = nowFn[0]
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS daily_stats (
			date TEXT PRIMARY KEY,
			sessions INTEGER NOT NULL DEFAULT 0,
			agents_spawned INTEGER NOT NULL DEFAULT 0,
			agents_completed INTEGER NOT NULL DEFAULT 0,
			tasks_completed INTEGER NOT NULL DEFAULT 0,
			deploys INTEGER NOT NULL DEFAULT 0,
			builds_failed INTEGER NOT NULL DEFAULT 0,
			tests_failed INTEGER NOT NULL DEFAULT 0,
			pushes INTEGER NOT NULL DEFAULT 0,
			incidents INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS daily_seen (
			date TEXT NOT NULL,
			kind TEXT NOT NULL,
			key TEXT NOT NULL,
			PRIMARY KEY (date, kind, key)
		) WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS daily_session_cost (
			date TEXT NOT NULL,
			session_id TEXT NOT NULL,
			base_usd REAL NOT NULL,
			max_usd REAL NOT NULL,
			PRIMARY KEY (date, session_id)
		) WITHOUT ROWID`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return nil, fmt.Errorf("init recap table: %w", err)
		}
	}
	return &Recap{db: db, now: now}, nil
}

// LocalDate formats t as local YYYY-MM-DD.
func LocalDate(t time.Time) string {
	return t.Local().Format("2006-01-02")
}

// IsRecapDate validates a calendar YYYY-MM-DD string.
func IsRecapDate(s string) bool {
	if !datePattern.MatchString(s) {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// Note counts a distinct entity (session, spawn, complete, task) once per day.
func (r *Recap) Note(kind, key string) {
	if r == nil || r.db == nil || key == "" {
		return
	}
	col := ""
	switch kind {
	case "session":
		col = "sessions"
	case "spawn":
		col = "agents_spawned"
	case "complete":
		col = "agents_completed"
	case "task":
		col = "tasks_completed"
	default:
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	date := LocalDate(r.now())
	res, err := r.db.Exec(`INSERT OR IGNORE INTO daily_seen (date, kind, key) VALUES (?, ?, ?)`, date, kind, key)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		r.bumpLocked(date, col)
	}
}

// Signal records signal counters and incident transitions.
func (r *Recap) Signal(sig SignalRecord) {
	if r == nil || r.db == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	nowMs := r.now().UnixMilli()
	date := LocalDate(r.now())

	if r.incidentOpen && r.lastFailure > 0 && nowMs-r.lastFailure >= IncidentQuietMs {
		r.incidentOpen = false
	}

	switch sig.Kind {
	case "deploy_success":
		r.bumpLocked(date, "deploys")
		r.incidentOpen = false
	case "deploy_fail":
		if !sig.Interrupted {
			r.lastFailure = nowMs
			if !r.incidentOpen {
				r.incidentOpen = true
				r.bumpLocked(date, "incidents")
			}
		}
	case "build_failed":
		if !sig.Interrupted {
			r.bumpLocked(date, "builds_failed")
			r.lastFailure = nowMs
		}
	case "test_failed":
		if !sig.Interrupted {
			r.bumpLocked(date, "tests_failed")
			r.lastFailure = nowMs
		}
	case "push_done":
		r.bumpLocked(date, "pushes")
	}
}

// Incident handles manual /incident ("declare") and /all-clear ("resolved").
func (r *Recap) Incident(action string) {
	if r == nil || r.db == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	nowMs := r.now().UnixMilli()
	date := LocalDate(r.now())
	if r.incidentOpen && r.lastFailure > 0 && nowMs-r.lastFailure >= IncidentQuietMs {
		r.incidentOpen = false
	}
	switch action {
	case "declare":
		r.lastFailure = nowMs
		if !r.incidentOpen {
			r.incidentOpen = true
			r.bumpLocked(date, "incidents")
		}
	case "resolved":
		r.incidentOpen = false
	}
}

// Cost updates daily payroll cost_usd for sessionID.
func (r *Recap) Cost(sessionID string, costUSD float64) {
	if r == nil || r.db == nil || sessionID == "" || costUSD < 0 || math.IsNaN(costUSD) || math.IsInf(costUSD, 0) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	date := LocalDate(r.now())
	var base, maxSeen float64
	err := r.db.QueryRow(`SELECT base_usd, max_usd FROM daily_session_cost WHERE date = ? AND session_id = ?`, date, sessionID).Scan(&base, &maxSeen)
	if err == sql.ErrNoRows {
		// Look back up to KeepKeysDays for previous day's max_usd.
		var prevMax float64
		_ = r.db.QueryRow(
			`SELECT max_usd FROM daily_session_cost WHERE session_id = ? AND date < ? ORDER BY date DESC LIMIT 1`,
			sessionID, date,
		).Scan(&prevMax)
		base = prevMax
		if costUSD < base {
			base = 0
		}
		maxSeen = costUSD
		_, _ = r.db.Exec(
			`INSERT INTO daily_session_cost (date, session_id, base_usd, max_usd) VALUES (?, ?, ?, ?)`,
			date, sessionID, base, maxSeen,
		)
	} else if err == nil {
		if costUSD > maxSeen {
			maxSeen = costUSD
			_, _ = r.db.Exec(
				`UPDATE daily_session_cost SET max_usd = ? WHERE date = ? AND session_id = ?`,
				maxSeen, date, sessionID,
			)
		}
	}

	var total float64
	_ = r.db.QueryRow(`SELECT COALESCE(SUM(MAX(0, max_usd - base_usd)), 0) FROM daily_session_cost WHERE date = ?`, date).Scan(&total)
	total = math.Round(total*1e6) / 1e6
	_, _ = r.db.Exec(`INSERT INTO daily_stats (date) VALUES (?) ON CONFLICT(date) DO NOTHING`, date)
	_, _ = r.db.Exec(`UPDATE daily_stats SET cost_usd = ? WHERE date = ?`, total, date)
}

// Get returns recap stats for date (YYYY-MM-DD).
func (r *Recap) Get(date string) RecapStats {
	today := LocalDate(r.now())
	out := RecapStats{Date: date, Today: date == today}
	if r == nil || r.db == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	_ = r.db.QueryRow(
		`SELECT sessions, agents_spawned, agents_completed, tasks_completed, deploys, builds_failed, tests_failed, pushes, incidents, cost_usd
		 FROM daily_stats WHERE date = ?`,
		date,
	).Scan(
		&out.Sessions, &out.AgentsSpawned, &out.AgentsCompleted, &out.TasksCompleted,
		&out.Deploys, &out.BuildsFailed, &out.TestsFailed, &out.Pushes, &out.Incidents, &out.CostUSD,
	)
	return out
}

// Today returns recap stats for today's local date.
func (r *Recap) Today() RecapStats {
	return r.Get(LocalDate(r.now()))
}

func (r *Recap) bumpLocked(date, col string) {
	if !countColumns[col] {
		return
	}
	_, _ = r.db.Exec(`INSERT INTO daily_stats (date) VALUES (?) ON CONFLICT(date) DO NOTHING`, date)
	_, _ = r.db.Exec(`UPDATE daily_stats SET `+col+` = `+col+` + 1 WHERE date = ?`, date)
}
