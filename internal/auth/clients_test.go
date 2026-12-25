package auth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryClientRepo struct {
	mu      sync.Mutex
	clients map[string]ClientRecord
}

func newMemoryClientRepo() *memoryClientRepo {
	return &memoryClientRepo{clients: map[string]ClientRecord{}}
}
func (r *memoryClientRepo) GetClient(name string) (ClientRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	client, ok := r.clients[name]
	return client, ok, nil
}
func (r *memoryClientRepo) ListClients() ([]ClientRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	clients := make([]ClientRecord, 0, len(r.clients))
	for _, client := range r.clients {
		clients = append(clients, client)
	}
	return clients, nil
}
func (r *memoryClientRepo) PutClient(client ClientRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clients[client.Name] = client
	return nil
}
func (r *memoryClientRepo) DeleteClient(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.clients, name)
	return nil
}

func TestPairingJoinBurnAndClientStore(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1_700_000_000, 0)

	legacy := filepath.Join(home, ClientsFile)
	if err := os.WriteFile(legacy, []byte("not valid clients json, ignore me"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := newMemoryClientRepo()
	store, err := NewClientStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	store.SetNow(func() time.Time { return now })

	pr, err := store.CreatePairing("work")
	if err != nil {
		t.Fatalf("CreatePairing: %v", err)
	}
	if len(pr.Code) < 10 { // 48 bits = 12 hex chars (>= 40 bits)
		t.Fatalf("pairing code too short: %q", pr.Code)
	}

	// 5 failed attempts burn the code.
	for i := 0; i < MaxPairingAttempts-1; i++ {
		if _, err := store.Join("000000000000"); err != ErrBadPairingCode {
			t.Fatalf("attempt %d: got %v, want ErrBadPairingCode", i+1, err)
		}
	}
	if _, err := store.Join("000000000000"); err != ErrPairingExhausted {
		t.Fatalf("5th attempt: got %v, want ErrPairingExhausted", err)
	}
	// Even the real code now fails.
	if _, err := store.Join(pr.Code); err != ErrBadPairingCode {
		t.Fatalf("burned code accepted: %v", err)
	}

	// Expiration after 5 minutes.
	pr2, err := store.CreatePairing("work")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(PairingTTL + time.Second)
	if _, err := store.Join(pr2.Code); err != ErrBadPairingCode {
		t.Fatalf("expired code accepted: %v", err)
	}

	// Successful join mints a unique 32-byte key and persists through the repository.
	pr3, err := store.CreatePairing("work")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rec, err := store.Join(pr3.Code, forbidden)
	if err != nil {
		t.Fatalf("Join failed: %v", err)
	}
	if rec.Name != "work" || len(rec.Key) != 64 || rec.Key == forbidden {
		t.Fatalf("unexpected ClientRecord: %+v", rec)
	}
	if raw, err := os.ReadFile(legacy); err != nil || string(raw) != "not valid clients json, ignore me" {
		t.Fatalf("legacy clients.json was read or changed: contents=%q err=%v", raw, err)
	}

	// A fresh ClientStore sees the same repository record and exposes no key in List.
	reloaded, err := NewClientStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reloaded.MatchKey(rec.Key); !ok || got.Name != "work" {
		t.Fatalf("MatchKey after reload = (%+v, %v)", got, ok)
	}
	public, err := reloaded.List()
	if err != nil || len(public) != 1 || public[0].Name != rec.Name || public[0].CreatedAt != rec.CreatedAt {
		t.Fatalf("List = (%+v, %v)", public, err)
	}
	encoded, err := json.Marshal(public)
	if err != nil || strings.Contains(string(encoded), rec.Key) {
		t.Fatal("client key unexpectedly exposed by List")
	}
	if ok, err := reloaded.Revoke("work"); err != nil || !ok {
		t.Fatalf("Revoke = (%v, %v)", ok, err)
	}
	if _, ok := reloaded.MatchKey(rec.Key); ok {
		t.Fatalf("revoked key still matched")
	}
}

func TestClientStoreRequiresPersistentRepository(t *testing.T) {
	if _, err := NewClientStore(nil); err == nil || err.Error() != "client store unavailable" {
		t.Fatalf("NewClientStore(nil) error=%v", err)
	}
}

func TestClientConfigSecurityChecks(t *testing.T) {
	home := t.TempDir()
	key := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// Non-loopback URL rejected.
	if err := WriteClientConfig(home, ClientConfig{Name: "work", URL: "http://192.168.1.10:3334", Key: key}); err == nil {
		t.Fatalf("expected error for non-loopback URL")
	}

	// Valid loopback config.
	if err := WriteClientConfig(home, ClientConfig{Name: "work", URL: "http://127.0.0.1:3334", Key: key}); err != nil {
		t.Fatalf("WriteClientConfig: %v", err)
	}
	cfg, exists, err := LoadClientConfig(home)
	if err != nil || !exists || cfg == nil || cfg.Key != key {
		t.Fatalf("LoadClientConfig = (%+v, %v, %v)", cfg, exists, err)
	}

	// Insecure permissions (0644) rejected.
	cfgPath := filepath.Join(home, ClientConfigFile)
	if err := os.Chmod(cfgPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, exists, err := LoadClientConfig(home); !exists || err == nil {
		t.Fatalf("expected error for 0644 client.json, got exists=%v err=%v", exists, err)
	}

	// Symlink rejected (O_NOFOLLOW).
	_ = os.Remove(cfgPath)
	target := filepath.Join(home, "target.json")
	_ = os.WriteFile(target, []byte(`{"name":"work","url":"http://127.0.0.1:3334","key":"`+key+`"}`), 0o600)
	_ = os.Symlink(target, cfgPath)
	if _, exists, err := LoadClientConfig(home); !exists || err == nil {
		t.Fatalf("expected error for symlinked client.json, got exists=%v err=%v", exists, err)
	}
}
