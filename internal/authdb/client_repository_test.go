package authdb

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/statedb"
)

func TestClientStorePersistsToStateDBAndIgnoresLegacyFile(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, auth.ClientsFile)
	legacyContents := []byte("invalid legacy client file")
	if err := os.WriteFile(legacy, legacyContents, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := NewClientStore(db)
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := store.CreatePairing("work")
	if err != nil {
		t.Fatal(err)
	}
	record, err := store.Join(pairing.Code)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := db.GetClient("work")
	if err != nil || stored.Key != record.Key || stored.CreatedAt != record.CreatedAt {
		t.Fatalf("stored=%+v record=%+v err=%v", stored, record, err)
	}

	reloaded, err := NewClientStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if matched, ok := reloaded.MatchKey(record.Key); !ok || matched.Name != "work" {
		t.Fatalf("MatchKey=%+v, %v", matched, ok)
	}
	list, err := reloaded.List()
	if err != nil || len(list) != 1 || list[0].Name != "work" {
		t.Fatalf("List=%+v err=%v", list, err)
	}
	if revoked, err := reloaded.Revoke("work"); err != nil || !revoked {
		t.Fatalf("Revoke=%v err=%v", revoked, err)
	}
	if _, err := db.GetClient("work"); err != statedb.ErrNotFound {
		t.Fatalf("revoked client still in DB: err=%v", err)
	}
	if raw, err := os.ReadFile(legacy); err != nil || string(raw) != string(legacyContents) {
		t.Fatalf("legacy file changed: %q err=%v", raw, err)
	}
}
