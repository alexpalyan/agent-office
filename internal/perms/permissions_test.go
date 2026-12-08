package perms

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/web"
)

func TestPermissionLifecycleAndRedaction(t *testing.T) {
	store := NewStore(nil)
	rec, _ := store.Create(CreateInput{
		SessionID:   "s1",
		ToolName:    "Bash",
		Summary:     "Run rm -rf",
		Detail:      "rm -rf /tmp/foo",
		Suggestions: []any{"allow Bash"},
		CallKey:     "ck-1",
		Nonce:       "nonce-1",
		WaitMs:      5000,
	})

	redacted := RedactPermission(rec)
	if redacted.Detail != "" || len(redacted.Suggestions) != 0 || redacted.CallKey != "" {
		t.Fatalf("RedactPermission leaked fields: %+v", redacted)
	}

	raw, err := json.Marshal(PermissionRecord{ID: "p-nil", SessionID: "s1", Status: "pending"})
	if err != nil {
		t.Fatalf("marshal nil Suggestions: %v", err)
	}
	if !strings.Contains(string(raw), `"suggestions":[]`) {
		t.Fatalf("expected \"suggestions\":[] in JSON, got %s", raw)
	}

	done := make(chan PermissionRecord, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		r, ok := store.WaitFor(ctx, rec.ID, 2*time.Second)
		if ok {
			done <- r
		}
	}()

	time.Sleep(20 * time.Millisecond)
	decided, code, errMsg := store.Decide(rec.ID, "allow")
	if code != 200 || errMsg != "" || decided.Status != "allowed" {
		t.Fatalf("Decide failed: code=%d err=%s rec=%+v", code, errMsg, decided)
	}

	waited := <-done
	if waited.Status != "allowed" || waited.Decision != "allow" {
		t.Fatalf("WaitFor returned unexpected record: %+v", waited)
	}

	// Second decision returns 409.
	_, code, _ = store.Decide(rec.ID, "deny")
	if code != 409 {
		t.Fatalf("expected 409 on double decide, got %d", code)
	}

	// allow-remember with empty suggestions returns 400.
	recNoSug, _ := store.Create(CreateInput{
		SessionID: "s1",
		ToolName:  "Bash",
		Nonce:     "nonce-2",
		WaitMs:    5000,
	})
	_, code, _ = store.Decide(recNoSug.ID, "allow-remember")
	if code != 400 {
		t.Fatalf("expected 400 for allow-remember with empty suggestions, got %d", code)
	}
}

func TestTerminalHandoffOnlyResolvesCodexPermissions(t *testing.T) {
	store := NewStore(nil)
	codex, _ := store.Create(CreateInput{SessionID: "codex:cx1", ToolName: "Bash", Nonce: "nonce", WaitMs: 5000})
	resolved, code, errMsg := store.Decide(codex.ID, "terminal")
	if code != 200 || errMsg != "" || resolved.Status != "resolved_elsewhere" || resolved.Decision != "terminal" || resolved.DecidedBy != "terminal" {
		t.Fatalf("terminal handoff did not resolve Codex permission: code=%d err=%s rec=%+v", code, errMsg, resolved)
	}

	scopedCodex, _ := store.Create(CreateInput{SessionID: "desktop-client/codex:cx2", ToolName: "Bash", Nonce: "nonce", WaitMs: 5000})
	scopedResolved, code, errMsg := store.Decide(scopedCodex.ID, "terminal")
	if code != 200 || errMsg != "" || scopedResolved.Status != "resolved_elsewhere" || scopedResolved.Decision != "terminal" {
		t.Fatalf("terminal handoff did not resolve scoped Codex permission: code=%d err=%s rec=%+v", code, errMsg, scopedResolved)
	}

	claude, _ := store.Create(CreateInput{SessionID: "claude-session", ToolName: "Bash", Nonce: "nonce", WaitMs: 5000})
	if _, code, _ := store.Decide(claude.ID, "terminal"); code != 400 {
		t.Fatalf("terminal handoff on Claude permission = %d, want 400", code)
	}
}

func TestPermissionNotifier(t *testing.T) {
	i18nStore := i18n.NewStore(web.Locales, "locales")
	sentCh := make(chan [2]string, 4)
	n := NewNotifier(
		i18nStore,
		func(title, msg string) { sentCh <- [2]string{title, msg} },
		func() bool { return true },
		func(id string) bool { return true },
	)
	n.delay = 10 * time.Millisecond
	n.throttle = 1 * time.Minute

	n.Schedule(PermissionRecord{
		ID:        "p1",
		SessionID: "antigravity:conv-1",
		Project:   "my\nproj",
		ToolName:  "Bash",
	})

	var got [2]string
	select {
	case got = <-sentCh:
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for permission notification")
	}
	if !strings.Contains(got[0], "Antigravity") || !strings.Contains(got[1], "my proj") {
		t.Fatalf("unexpected notification text: %+v", got)
	}

	// Throttled within 60s for same session.
	n.Schedule(PermissionRecord{ID: "p2", SessionID: "antigravity:conv-1", Project: "myproj", ToolName: "Read"})
	select {
	case extra := <-sentCh:
		t.Fatalf("expected throttled second notification, got %+v", extra)
	case <-time.After(50 * time.Millisecond):
	}
}
