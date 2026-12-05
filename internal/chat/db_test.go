package chat

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestChatDBLifecycleAndMigrations(t *testing.T) {
	home := filepath.Join(t.TempDir(), "office-home")

	// Simulate an older DB without recipient, msg_type, read_at.
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyDB, err := sql.Open("sqlite", filepath.Join(home, "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacyDB.Exec(`
		CREATE TABLE messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			sender TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'default',
			text TEXT NOT NULL,
			timestamp INTEGER NOT NULL,
			is_system INTEGER NOT NULL DEFAULT 0,
			reactions TEXT NOT NULL DEFAULT '[]',
			thread_id INTEGER,
			seen INTEGER NOT NULL DEFAULT 0
		)
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = legacyDB.Close()

	db, err := OpenDB(home)
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	defer db.Close()

	// Check 0600 permissions on chat.db.
	st, err := os.Stat(filepath.Join(home, "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("chat.db perm = %o, want 0600", st.Mode().Perm())
	}

	// Add normal message + transcript message.
	m1, err := db.AddMessage(AddMessageOptions{Sender: "Boss", Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	promptType := "prompt"
	_, err = db.AddMessage(AddMessageOptions{Sender: "Boss", Text: "secret prompt", MsgType: &promptType})
	if err != nil {
		t.Fatal(err)
	}

	// Without transcript=true, prompt row is filtered out.
	msgs, err := db.GetMessages(GetMessagesOptions{Limit: 50, Transcript: false})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Text != "hello" {
		t.Fatalf("expected 1 non-transcript message, got %+v", msgs)
	}

	// With transcript=true, both rows appear.
	all, err := db.GetMessages(GetMessagesOptions{Limit: 50, Transcript: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 messages with transcript=true, got %d", len(all))
	}

	// Toggle reactions and seen.
	reactions, err := db.AddReaction(m1.ID, "👍")
	if err != nil || len(reactions) != 1 || reactions[0] != "👍" {
		t.Fatalf("AddReaction add failed: %v, %v", reactions, err)
	}
	reactions, err = db.AddReaction(m1.ID, "👍")
	if err != nil || len(reactions) != 0 {
		t.Fatalf("AddReaction remove failed: %v, %v", reactions, err)
	}

	if err := db.MarkSeen(m1.ID); err != nil {
		t.Fatal(err)
	}

	// Directed inbox & MarkInboxRead.
	recip := "Reviewer"
	_, err = db.AddMessage(AddMessageOptions{Sender: "Boss", Text: "review PR", Recipient: &recip})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MarkInboxRead([]string{"reviewer"}); err != nil {
		t.Fatal(err)
	}
	inbox, err := db.GetMessages(GetMessagesOptions{Recipient: "Reviewer", Limit: 10})
	if err != nil || len(inbox) != 1 || inbox[0].ReadAt == nil {
		t.Fatalf("expected inbox message to be marked read, got %+v (err=%v)", inbox, err)
	}
}
