package statedb

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	_ "modernc.org/sqlite"
)

const SchemaVersion = 4
const EndedHiredRetention = 24 * time.Hour

var ErrConflict = errors.New("state conflict")
var ErrNotFound = errors.New("state record not found")
var ErrExpired = errors.New("state record expired")

type DB struct {
	sql     *sql.DB
	homeDir string
}

func Open(homeDir string) (*DB, error) {
	if err := auth.EnsureDirPrivate(homeDir); err != nil {
		return nil, fmt.Errorf("ensure state directory: %w", err)
	}
	path := filepath.Join(homeDir, "state.db")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, fmt.Errorf("create state.db: %w", err)
		}
		_ = f.Close()
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("open state.db: %w", err)
	}
	db.SetMaxOpenConns(1)
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || !strings.EqualFold(mode, "wal") {
		_ = db.Close()
		return nil, fmt.Errorf("state.db WAL unavailable: mode=%q err=%v", mode, err)
	}
	RepairPrivateModes(homeDir)
	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &DB{sql: db, homeDir: homeDir}, nil
}

func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	return d.sql.Close()
}
func (d *DB) Raw() *sql.DB { return d.sql }

func RepairPrivateModes(homeDir string) {
	if runtime.GOOS == "windows" {
		return
	}
	_ = os.Chmod(homeDir, 0o700)
	for _, n := range []string{"state.db", "state.db-wal", "state.db-shm"} {
		p := filepath.Join(homeDir, n)
		if _, e := os.Stat(p); e == nil {
			_ = os.Chmod(p, 0o600)
		}
	}
}

var migrations = []string{`
CREATE TABLE schema_version(version INTEGER NOT NULL);
INSERT INTO schema_version(version) VALUES (1);
CREATE TABLE panes(origin TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL, tool TEXT NOT NULL, pane_id TEXT NOT NULL, worklane_id TEXT NOT NULL DEFAULT '', socket TEXT NOT NULL DEFAULT '', cli TEXT NOT NULL DEFAULT '', token TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL, PRIMARY KEY(origin,session_id));
CREATE INDEX panes_pane_id ON panes(pane_id);
CREATE TABLE launches(launch_id TEXT PRIMARY KEY, agent TEXT NOT NULL, model TEXT NOT NULL DEFAULT '', effort TEXT NOT NULL DEFAULT '', role_prompt TEXT NOT NULL DEFAULT '', agent_args_json TEXT NOT NULL DEFAULT '[]', task TEXT NOT NULL DEFAULT '', bin_path TEXT NOT NULL DEFAULT '', worklane_id TEXT NOT NULL DEFAULT '', requested_by TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, ready_pane_id TEXT NOT NULL DEFAULT '', ready_at INTEGER, state TEXT NOT NULL CHECK(state IN ('pending','ready','failed','expired')));
CREATE TABLE hired(pane_id TEXT PRIMARY KEY, launch_id TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL, worklane_id TEXT NOT NULL DEFAULT '', pid INTEGER NOT NULL DEFAULT 0, agent_pid INTEGER NOT NULL, boot_time INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, transcript_path TEXT NOT NULL DEFAULT '', last_answer_at INTEGER, dismissing_at INTEGER, origin TEXT NOT NULL DEFAULT '');
CREATE INDEX hired_worklane_id ON hired(worklane_id);
CREATE INDEX hired_origin ON hired(origin);
CREATE TABLE prompt_queue(id TEXT PRIMARY KEY, session_id TEXT NOT NULL, text TEXT NOT NULL, from_who TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, claimed_at INTEGER);
CREATE INDEX prompt_queue_session_claimed ON prompt_queue(session_id,claimed_at);
CREATE TABLE interrupts(session_id TEXT PRIMARY KEY, created_at INTEGER NOT NULL);
CREATE TABLE clients(name TEXT PRIMARY KEY, key TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE usage_limits(origin TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL, family TEXT NOT NULL, five_hour REAL, five_hour_resets_at REAL, seven_day REAL, seven_day_resets_at REAL, updated_at INTEGER NOT NULL, PRIMARY KEY(origin,agent,family));
`, `
ALTER TABLE launches ADD COLUMN origin TEXT NOT NULL DEFAULT '';
ALTER TABLE launches ADD COLUMN claimed_at INTEGER;
ALTER TABLE launches ADD COLUMN cwd TEXT NOT NULL DEFAULT '';
ALTER TABLE launches ADD COLUMN title TEXT NOT NULL DEFAULT '';
UPDATE schema_version SET version=2;
`, `
ALTER TABLE hired ADD COLUMN session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE hired ADD COLUMN ended_at INTEGER;
ALTER TABLE launches ADD COLUMN resume_session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE launches ADD COLUMN resume_latest INTEGER NOT NULL DEFAULT 0;
UPDATE schema_version SET version=3;
`, `
ALTER TABLE hired ADD COLUMN resume_failed INTEGER NOT NULL DEFAULT 0;
UPDATE schema_version SET version=4;
`}

func migrate(db *sql.DB) error {
	var exists int
	err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='schema_version'").Scan(&exists)
	if err != nil {
		return fmt.Errorf("inspect state schema: %w", err)
	}
	version := 0
	if exists > 0 {
		if err = db.QueryRow("SELECT version FROM schema_version LIMIT 1").Scan(&version); err != nil {
			return fmt.Errorf("read state schema version: %w", err)
		}
	}
	if version > len(migrations) {
		return fmt.Errorf("state-schema-newer: database version %d, supported version %d", version, len(migrations))
	}
	for i := version; i < len(migrations); i++ {
		tx, e := db.Begin()
		if e != nil {
			return e
		}
		if _, e = tx.Exec(migrations[i]); e != nil {
			_ = tx.Rollback()
			return fmt.Errorf("state migration %d: %w", i+1, e)
		}
		if i > 0 {
			if _, e = tx.Exec("UPDATE schema_version SET version=?", i+1); e != nil {
				_ = tx.Rollback()
				return e
			}
		}
		if e = tx.Commit(); e != nil {
			return e
		}
	}
	return nil
}

func nowMS() int64 { return time.Now().UTC().UnixMilli() }
