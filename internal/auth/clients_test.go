package auth

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPairingJoinBurnAndClientStore(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1_700_000_000, 0)

	store, err := NewClientStore(home)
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

	// Successful join mints 32-byte key (64 hex), distinct from forbidden keys, persisted in 0600 clients.json.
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
	st, err := os.Stat(filepath.Join(home, ClientsFile))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("clients.json stat = (%v, %v), want 0600", st, err)
	}

	// Reload from disk and verify MatchKey & Revoke.
	reloaded, err := NewClientStore(home)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reloaded.MatchKey(rec.Key); !ok || got.Name != "work" {
		t.Fatalf("MatchKey after reload = (%+v, %v)", got, ok)
	}
	if ok, err := reloaded.Revoke("work"); err != nil || !ok {
		t.Fatalf("Revoke = (%v, %v)", ok, err)
	}
	if _, ok := reloaded.MatchKey(rec.Key); ok {
		t.Fatalf("revoked key still matched")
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
