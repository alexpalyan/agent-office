package statedb

import (
	"database/sql"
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

func TestOpenMigratesVersionTwoToCurrent(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "state.db")
	raw, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:2] {
		if _, err := raw.Exec(migration); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.Raw().QueryRow(`SELECT version FROM schema_version`).Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("schema version=%d err=%v", version, err)
	}
	for _, column := range []string{"session_id", "ended_at", "resume_failed"} {
		var found int
		if err := db.Raw().QueryRow(`SELECT count(*) FROM pragma_table_info('hired') WHERE name=?`, column).Scan(&found); err != nil || found != 1 {
			t.Fatalf("hired.%s found=%d err=%v", column, found, err)
		}
	}
}

func TestPutPaneRecordsResumeFailureOnceAndKeepsSessionUpdated(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	launchID := strings.Repeat("b", 32)
	if err := db.PutLaunch(Launch{LaunchID: launchID, Origin: "client", Agent: "claude", Model: "default", ResumeSessionID: "claude:expected-session"}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutHired(Hired{PaneID: "pane-1", LaunchID: launchID, Origin: "client", Agent: "claude", AgentPID: 42, CreatedAt: nowMS()}); err != nil {
		t.Fatal(err)
	}
	failed, err := db.PutPaneWithResumeStatus(Pane{Origin: "client", SessionID: "claude:new-session", PaneID: "pane-1"})
	if err != nil || !failed {
		t.Fatalf("first mismatched binding failed=%v err=%v", failed, err)
	}
	stored, err := db.GetHiredForOrigin("client", "pane-1")
	if err != nil || !stored.ResumeFailed || stored.SessionID != "claude:new-session" {
		t.Fatalf("failed resume record=%+v err=%v", stored, err)
	}
	failed, err = db.PutPaneWithResumeStatus(Pane{Origin: "client", SessionID: "claude:after-clear", PaneID: "pane-1"})
	if err != nil || failed {
		t.Fatalf("later session event failed=%v err=%v", failed, err)
	}
	stored, err = db.GetHiredForOrigin("client", "pane-1")
	if err != nil || !stored.ResumeFailed || stored.SessionID != "claude:after-clear" {
		t.Fatalf("session update record=%+v err=%v", stored, err)
	}
}

func TestSuccessfulResumeThenClearKeepsHiredActive(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	launchID := strings.Repeat("c", 32)
	if err := db.PutLaunch(Launch{LaunchID: launchID, Origin: "client", Agent: "claude", Model: "default", ResumeSessionID: "claude:expected-session"}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutHired(Hired{PaneID: "pane-2", LaunchID: launchID, Origin: "client", Agent: "claude", AgentPID: 43, CreatedAt: nowMS()}); err != nil {
		t.Fatal(err)
	}
	if failed, err := db.PutPaneWithResumeStatus(Pane{Origin: "client", SessionID: "claude:expected-session", PaneID: "pane-2"}); err != nil || failed {
		t.Fatalf("matching resume failed=%v err=%v", failed, err)
	}
	if err := db.DeletePane("client", "claude:expected-session"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutPane(Pane{Origin: "client", SessionID: "claude:after-clear", PaneID: "pane-2"}); err != nil {
		t.Fatal(err)
	}
	stored, err := db.GetHiredForOrigin("client", "pane-2")
	if err != nil || stored.EndedAt != nil || stored.ResumeFailed || stored.SessionID != "claude:after-clear" {
		t.Fatalf("hire did not survive /clear: hired=%+v err=%v", stored, err)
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

func TestHiredEndSessionAndRetention(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	launchID := strings.Repeat("a", 32)
	if err := db.PutLaunch(Launch{LaunchID: launchID, Agent: "claude", Model: "default"}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutPane(Pane{SessionID: "claude:session-1", Tool: "claude", PaneID: "pane-1"}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutHired(Hired{PaneID: "pane-1", LaunchID: launchID, Agent: "claude", AgentPID: 42, Origin: ""}); err != nil {
		t.Fatal(err)
	}
	active, err := db.GetHiredForOrigin("", "pane-1")
	if err != nil || active.SessionID != "claude:session-1" || active.EndedAt != nil {
		t.Fatalf("active hired=%+v err=%v", active, err)
	}
	if err := db.EndHiredForSession("client", "claude:session-1"); err != nil {
		t.Fatal(err)
	}
	if active, err := db.GetHiredForOrigin("", "pane-1"); err != nil || active.SessionID != "claude:session-1" {
		t.Fatalf("cross-origin end affected owner record: hired=%+v err=%v", active, err)
	}
	if err := db.EndHiredForSession("", "claude:session-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetHiredForOrigin("", "pane-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ended hired record remains active: %v", err)
	}
	retained, err := db.GetRetainedHiredForOrigin("", "pane-1")
	if err != nil || retained.EndedAt == nil || retained.SessionID != "claude:session-1" {
		t.Fatalf("retained hired=%+v err=%v", retained, err)
	}
	if err := db.UpdateHiredForOrigin("", "pane-1", 42, HiredPatch{LastAnswerAt: ptrInt64(1)}); !errors.Is(err, ErrConflict) {
		t.Fatalf("ended CAS error=%v", err)
	}
	if n, err := db.PruneEndedHired(*retained.EndedAt - 1); err != nil || n != 0 {
		t.Fatalf("early prune count=%d err=%v", n, err)
	}
	if n, err := db.PruneEndedHired(*retained.EndedAt); err != nil || n != 1 {
		t.Fatalf("prune count=%d err=%v", n, err)
	}
	if _, err := db.GetRetainedHiredForOrigin("", "pane-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retained row remains: %v", err)
	}
	if _, err := db.GetLaunch(launchID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("orphan launch remains after retention: %v", err)
	}
}

func ptrInt64(value int64) *int64 { return &value }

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

func TestClaimInterruptHasOneWinner(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const sessionID = "interrupt-race"
	if err := db.PutInterrupt(Interrupt{SessionID: sessionID}); err != nil {
		t.Fatal(err)
	}
	const callers = 12
	start := make(chan struct{})
	results := make(chan bool, callers)
	errCh := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			claimed, err := db.ClaimInterrupt(sessionID)
			results <- claimed
			errCh <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errCh)
	winners := 0
	for claimed := range results {
		if claimed {
			winners++
		}
	}
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("ClaimInterrupt winners = %d, want exactly one", winners)
	}
}
