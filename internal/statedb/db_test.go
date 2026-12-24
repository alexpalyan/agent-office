package statedb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenMigrationsModesAndNewerSchema(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	d, e := Open(home)
	if e != nil {
		t.Fatal(e)
	}
	var v int
	if e = d.Raw().QueryRow("SELECT version FROM schema_version").Scan(&v); e != nil || v != SchemaVersion {
		t.Fatalf("version %d err %v", v, e)
	}
	if e = d.Close(); e != nil {
		t.Fatal(e)
	}
	d, e = Open(home)
	if e != nil {
		t.Fatal(e)
	}
	_ = d.Close()
	if st, e := os.Stat(filepath.Join(home, "state.db")); e != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("db mode %v err %v", st, e)
	}
	if st, e := os.Stat(home); e != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v err %v", st, e)
	}
	raw, e := os.OpenFile(filepath.Join(home, "state.db"), os.O_RDWR, 0)
	if e != nil {
		t.Fatal(e)
	}
	raw.Close()
	d, e = Open(home)
	if e != nil {
		t.Fatal(e)
	}
	_, e = d.Raw().Exec("UPDATE schema_version SET version=?", SchemaVersion+1)
	if e != nil {
		t.Fatal(e)
	}
	_ = d.Close()
	if _, e = Open(home); e == nil || !contains(e.Error(), "state-schema-newer") {
		t.Fatalf("newer schema error = %v", e)
	}
}
func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestPaneOriginAndHiredCAS(t *testing.T) {
	d, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	for _, origin := range []string{"", "client"} {
		if e = d.PutPane(Pane{Origin: origin, SessionID: "same", PaneID: "pane", Token: "secret"}); e != nil {
			t.Fatal(e)
		}
	}
	panes, e := d.ListPanes("")
	if e != nil || len(panes) != 1 {
		t.Fatalf("panes=%v err=%v", panes, e)
	}
	h := Hired{PaneID: "p", Agent: "a", AgentPID: 42}
	if e = d.PutHired(h); e != nil {
		t.Fatal(e)
	}
	v := "/tmp/log"
	if e = d.UpdateHired("p", 42, HiredPatch{TranscriptPath: &v}); e != nil {
		t.Fatal(e)
	}
	if e = d.UpdateHired("p", 43, HiredPatch{}); !errors.Is(e, ErrConflict) {
		t.Fatalf("CAS error = %v", e)
	}
}

func TestClientMatchesClientStoreKey(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	want := Client{Name: "work", Key: "raw-hmac-key", CreatedAt: 1234}
	if err := d.PutClient(want); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetClient("work")
	if err != nil || *got != want {
		t.Fatalf("client=%+v err=%v", got, err)
	}
	rows, err := d.ListClients()
	if err != nil || len(rows) != 1 || rows[0] != want {
		t.Fatalf("clients=%+v err=%v", rows, err)
	}
	if err := d.DeleteClient("work"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetClient("work"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted client error=%v", err)
	}
}

func TestUsageLimitUpsertNullableValuesAndDeleteByOrigin(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	five := 12.5
	want := UsageLimit{Origin: "work", Agent: "claude", Family: "claude", FiveHour: &five, UpdatedAt: 123}
	if err := d.PutUsageLimit(want); err != nil {
		t.Fatal(err)
	}
	// An upsert can also persist SQL NULL values, matching state.UsageLimit pointers.
	if err := d.PutUsageLimit(UsageLimit{Origin: "work", Agent: "codex", Family: "codex", UpdatedAt: 124}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutUsageLimit(UsageLimit{Origin: "", Agent: "claude", Family: "claude", UpdatedAt: 125}); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListUsageLimits("work")
	if err != nil || len(rows) != 2 || rows[1].FiveHour != nil {
		t.Fatalf("limits=%+v err=%v", rows, err)
	}
	if err := d.DeleteUsageLimits("work"); err != nil {
		t.Fatal(err)
	}
	rows, err = d.ListUsageLimits("work")
	if err != nil || len(rows) != 0 {
		t.Fatalf("remaining limits=%+v err=%v", rows, err)
	}
	rows, err = d.ListUsageLimits("")
	if err != nil || len(rows) != 1 {
		t.Fatalf("other origin limits=%+v err=%v", rows, err)
	}
}

func TestLaunchTransitionsAndConcurrentClaim(t *testing.T) {
	d, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	if e = d.PutLaunch(Launch{LaunchID: "l", Agent: "a"}); e != nil {
		t.Fatal(e)
	}
	ok, e := d.TransitionLaunch("l", "ready", "p")
	if e != nil || !ok {
		t.Fatalf("transition=%v err=%v", ok, e)
	}
	ok, e = d.TransitionLaunch("l", "failed", "")
	if e != nil || ok {
		t.Fatalf("second transition=%v err=%v", ok, e)
	}
	for i := 0; i < 30; i++ {
		if e = d.PutPrompt(Prompt{ID: fmt.Sprint(i), SessionID: "s", Text: "x", CreatedAt: int64(i + 1)}); e != nil {
			t.Fatal(e)
		}
	}
	var mu sync.Mutex
	claimed := map[string]bool{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				p, e := d.Claim("s")
				if errors.Is(e, ErrNotFound) {
					return
				}
				if e != nil {
					t.Errorf("claim: %v", e)
					return
				}
				mu.Lock()
				if claimed[p.ID] {
					t.Errorf("duplicate claim %s", p.ID)
				}
				claimed[p.ID] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(claimed) != 30 {
		t.Fatalf("claimed %d", len(claimed))
	}
}

func TestClaimLaunchExpiresAndCanBeClaimedOnlyOnce(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	now := time.Now().UTC()
	if err := d.PutLaunch(Launch{LaunchID: "expired", Agent: "claude", CreatedAt: now.Add(-3 * time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimLaunch("", "expired", now, 2*time.Minute); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired claim error=%v", err)
	}
	expired, err := d.GetLaunch("expired")
	if err != nil || expired.State != "expired" {
		t.Fatalf("expired launch=%+v err=%v", expired, err)
	}
	if err := d.PutLaunch(Launch{LaunchID: "one-shot", Agent: "claude", CreatedAt: now.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.ClaimLaunch("", "one-shot", now, 2*time.Minute); err == nil {
				wins.Add(1)
			} else if !errors.Is(err, ErrConflict) {
				t.Errorf("claim error=%v", err)
			}
		}()
	}
	wg.Wait()
	if got := wins.Load(); got != 1 {
		t.Fatalf("claim winners=%d, want 1", got)
	}
}
