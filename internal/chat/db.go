package chat

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	_ "modernc.org/sqlite"
)

// MaxReactions is the maximum number of distinct emoji reactions on a message.
const MaxReactions = 20

// Message mirrors a row in chat.db's messages table.
type Message struct {
	ID        int64   `json:"id"`
	Sender    string  `json:"sender"`
	Role      string  `json:"role"`
	Text      string  `json:"text"`
	Timestamp int64   `json:"timestamp"`
	IsSystem  int     `json:"is_system"`
	Reactions string  `json:"reactions"`
	ThreadID  *int64  `json:"thread_id"`
	Seen      int     `json:"seen"`
	Recipient *string `json:"recipient"`
	MsgType   *string `json:"msg_type"`
	ReadAt    *int64  `json:"read_at"`
}

// AddMessageOptions configures inserting a chat message.
type AddMessageOptions struct {
	Sender    string
	Role      string
	Text      string
	IsSystem  bool
	ThreadID  *int64
	Recipient *string
	MsgType   *string
}

// GetMessagesOptions configures querying chat messages.
type GetMessagesOptions struct {
	Since      int64
	Limit      int
	Recipient  string
	Transcript bool
}

// DB wraps the SQLite chat database ($AGENT_OFFICE_HOME/chat.db).
type DB struct {
	sql     *sql.DB
	homeDir string
}

// OpenDB opens (or creates) chat.db in homeDir with WAL mode, column migrations, and 0600 permissions.
func OpenDB(homeDir string) (*DB, error) {
	if err := auth.EnsureDirPrivate(homeDir); err != nil {
		return nil, fmt.Errorf("ensure home dir: %w", err)
	}

	dbPath := filepath.Join(homeDir, "chat.db")
	// Pre-create with 0600 so SQLite never starts with a wider umask-derived mode.
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, fmt.Errorf("create chat.db: %w", err)
		}
		_ = f.Close()
	}

	dsn := dbPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open chat.db: %w", err)
	}
	// Single connection keeps SQLite WAL writes serialized without SQLITE_BUSY races.
	sqlDB.SetMaxOpenConns(1)

	var journalMode string
	if err := sqlDB.QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil || !strings.EqualFold(journalMode, "wal") {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("expected WAL journal_mode, got %q (err=%v)", journalMode, err)
	}

	RepairPrivateModes(homeDir)

	if err := initSchema(sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &DB{sql: sqlDB, homeDir: homeDir}, nil
}

// Close closes the underlying SQLite connection.
func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	return d.sql.Close()
}

// Raw returns the underlying *sql.DB (for sharing chat.db with recap in later stages).
func (d *DB) Raw() *sql.DB {
	return d.sql
}

// RepairPrivateModes enforces 0700 on homeDir and 0600 on chat.db, chat.db-wal, and chat.db-shm.
func RepairPrivateModes(homeDir string) {
	if runtime.GOOS == "windows" {
		return
	}
	_ = os.Chmod(homeDir, 0o700)
	for _, name := range []string{"chat.db", "chat.db-wal", "chat.db-shm"} {
		p := filepath.Join(homeDir, name)
		if _, err := os.Stat(p); err == nil {
			_ = os.Chmod(p, 0o600)
		}
	}
}

func initSchema(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			sender     TEXT    NOT NULL,
			role       TEXT    NOT NULL DEFAULT 'default',
			text       TEXT    NOT NULL,
			timestamp  INTEGER NOT NULL,
			is_system  INTEGER NOT NULL DEFAULT 0,
			reactions  TEXT    NOT NULL DEFAULT '[]',
			thread_id  INTEGER,
			seen       INTEGER NOT NULL DEFAULT 0
		)
	`)
	if err != nil {
		return fmt.Errorf("create messages table: %w", err)
	}

	rows, err := db.Query("PRAGMA table_info(messages)")
	if err != nil {
		return fmt.Errorf("inspect messages columns: %w", err)
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dfltValue sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan table_info: %w", err)
		}
		cols[name] = true
	}
	_ = rows.Close()

	migrations := [][2]string{
		{"recipient", "recipient TEXT"},
		{"msg_type", "msg_type TEXT"},
		{"read_at", "read_at INTEGER"},
	}
	for _, m := range migrations {
		if !cols[m[0]] {
			if _, err := db.Exec("ALTER TABLE messages ADD COLUMN " + m[1]); err != nil {
				return fmt.Errorf("migrate column %s: %w", m[0], err)
			}
		}
	}
	return nil
}

const transcriptFilter = "(? = 1 OR msg_type IS NULL OR msg_type NOT IN ('prompt', 'reply', 'thought'))"

// AddMessage inserts a new message and returns the stored row.
func (d *DB) AddMessage(opts AddMessageOptions) (*Message, error) {
	role := opts.Role
	if role == "" {
		role = "default"
	}
	isSys := 0
	if opts.IsSystem {
		isSys = 1
	}
	ts := time.Now().UnixMilli()

	res, err := d.sql.Exec(
		`INSERT INTO messages (sender, role, text, timestamp, is_system, thread_id, recipient, msg_type)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		opts.Sender, role, opts.Text, ts, isSys, opts.ThreadID, opts.Recipient, opts.MsgType,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	RepairPrivateModes(d.homeDir)
	return d.getByID(id)
}

func (d *DB) getByID(id int64) (*Message, error) {
	row := d.sql.QueryRow(
		`SELECT id, sender, role, text, timestamp, is_system, reactions, thread_id, seen, recipient, msg_type, read_at
		 FROM messages WHERE id = ?`,
		id,
	)
	return scanMessage(row)
}

// GetMessages retrieves recent messages matching opts.
func (d *DB) GetMessages(opts GetMessagesOptions) ([]Message, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	transcript := 0
	if opts.Transcript {
		transcript = 1
	}

	var rows *sql.Rows
	var err error
	switch {
	case opts.Recipient != "":
		rows, err = d.sql.Query(
			`SELECT id, sender, role, text, timestamp, is_system, reactions, thread_id, seen, recipient, msg_type, read_at
			 FROM (
				SELECT * FROM messages
				WHERE recipient = ? COLLATE NOCASE AND timestamp > ? AND `+transcriptFilter+`
				ORDER BY timestamp DESC, id DESC LIMIT ?
			 ) ORDER BY timestamp ASC, id ASC`,
			opts.Recipient, opts.Since, transcript, limit,
		)
	case opts.Since > 0:
		rows, err = d.sql.Query(
			`SELECT id, sender, role, text, timestamp, is_system, reactions, thread_id, seen, recipient, msg_type, read_at
			 FROM messages
			 WHERE timestamp > ? AND `+transcriptFilter+`
			 ORDER BY timestamp ASC, id ASC LIMIT ?`,
			opts.Since, transcript, limit,
		)
	default:
		rows, err = d.sql.Query(
			`SELECT id, sender, role, text, timestamp, is_system, reactions, thread_id, seen, recipient, msg_type, read_at
			 FROM (
				SELECT * FROM messages
				WHERE `+transcriptFilter+`
				ORDER BY timestamp DESC, id DESC LIMIT ?
			 ) ORDER BY timestamp ASC, id ASC`,
			transcript, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// MarkInboxRead marks directed messages for any of names as read.
func (d *DB) MarkInboxRead(names []string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UnixMilli()
	stmt, err := tx.Prepare(`UPDATE messages SET read_at = ? WHERE read_at IS NULL AND recipient = ? COLLATE NOCASE`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, name := range names {
		if name == "" {
			continue
		}
		if _, err := stmt.Exec(now, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MarkSeen marks a message as seen.
func (d *DB) MarkSeen(messageID int64) error {
	_, err := d.sql.Exec(`UPDATE messages SET seen = 1 WHERE id = ?`, messageID)
	return err
}

// AddReaction toggles an emoji reaction on a message (capped at MaxReactions).
func (d *DB) AddReaction(messageID int64, emoji string) ([]string, error) {
	var raw string
	err := d.sql.QueryRow(`SELECT reactions FROM messages WHERE id = ?`, messageID).Scan(&raw)
	if err == sql.ErrNoRows {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}

	var reactions []string
	if err := json.Unmarshal([]byte(raw), &reactions); err != nil {
		reactions = []string{}
	}

	idx := -1
	for i, r := range reactions {
		if r == emoji {
			idx = i
			break
		}
	}
	if idx == -1 {
		if len(reactions) >= MaxReactions {
			return reactions, nil
		}
		reactions = append(reactions, emoji)
	} else {
		reactions = append(reactions[:idx], reactions[idx+1:]...)
	}

	encoded, err := json.Marshal(reactions)
	if err != nil {
		return nil, err
	}
	if _, err := d.sql.Exec(`UPDATE messages SET reactions = ? WHERE id = ?`, string(encoded), messageID); err != nil {
		return nil, err
	}
	return reactions, nil
}

// GetThread returns all messages belonging to threadID in chronological order.
func (d *DB) GetThread(threadID int64) ([]Message, error) {
	rows, err := d.sql.Query(
		`SELECT id, sender, role, text, timestamp, is_system, reactions, thread_id, seen, recipient, msg_type, read_at
		 FROM messages WHERE thread_id = ? ORDER BY timestamp ASC, id ASC`,
		threadID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanMessage(s scanner) (*Message, error) {
	var m Message
	var threadID, readAt sql.NullInt64
	var recipient, msgType sql.NullString
	err := s.Scan(
		&m.ID, &m.Sender, &m.Role, &m.Text, &m.Timestamp, &m.IsSystem,
		&m.Reactions, &threadID, &m.Seen, &recipient, &msgType, &readAt,
	)
	if err != nil {
		return nil, err
	}
	if threadID.Valid {
		v := threadID.Int64
		m.ThreadID = &v
	}
	if recipient.Valid {
		v := recipient.String
		m.Recipient = &v
	}
	if msgType.Valid {
		v := msgType.String
		m.MsgType = &v
	}
	if readAt.Valid {
		v := readAt.Int64
		m.ReadAt = &v
	}
	return &m, nil
}
