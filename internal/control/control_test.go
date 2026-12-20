package control

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexPathUsesConfiguredBinary(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "codex-real")
	link := filepath.Join(dir, "codex-link")
	if err := os.WriteFile(real, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_OFFICE_CODEX_BIN", link)
	got, err := codexPath()
	if err != nil || got != link {
		t.Fatalf("codexPath()=%q, %v; want %q", got, err, link)
	}
	t.Setenv("AGENT_OFFICE_CODEX_BIN", filepath.Join(dir, "missing"))
	if _, err := codexPath(); err == nil || !strings.Contains(err.Error(), "invalid-agent-bin") {
		t.Fatalf("invalid configured path error=%v", err)
	}
}

func fakeCodex(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	wrapped := "if [ \"$1\" = app-server ]; then printf 'not running\\n'; exit 0; fi\n" + body + "\n"
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+wrapped), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestDeliverCodexPassesExactArgs(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.bin")
	fakeCodex(t, `printf '%s\0' "$@" > "$ARGS_FILE"`)
	t.Setenv("ARGS_FILE", argsFile)
	text := "-x\n--help\n- пункт списку"
	got := Deliver(context.Background(), Request{SessionID: "codex:thread-123", Tool: "codex", Text: text})
	if !got.OK {
		t.Fatalf("Deliver() = %+v", got)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	want := []string{"queue", "--thread=thread-123", "--message=" + text}
	if len(args) != len(want) {
		t.Fatalf("args = %#v", args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("args = %#v, want %#v", args, want)
		}
	}
}

func TestDeliverCodexFailureAndTimeout(t *testing.T) {
	t.Run("nonzero", func(t *testing.T) {
		fakeCodex(t, "exit 7")
		got := Deliver(context.Background(), Request{SessionID: "codex:thread", Tool: "codex", Text: "secret prompt"})
		if got.OK || got.Reason != "codex-failed" {
			t.Fatalf("Deliver() = %+v", got)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		fakeCodex(t, "exec /bin/sleep 2")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		got := Deliver(ctx, Request{SessionID: "codex:thread", Tool: "codex", Text: "prompt"})
		if got.OK || got.Reason != "timeout" {
			t.Fatalf("Deliver() = %+v", got)
		}
	})
}

func TestDeliverRejectsUnsupportedOrMalformedSession(t *testing.T) {
	for _, req := range []Request{
		{SessionID: "codex:thread", Tool: "claude", Text: "x"},
		{SessionID: "work/codex:thread", Tool: "codex", Text: "x"},
	} {
		got := Deliver(context.Background(), req)
		if got.OK || strings.TrimSpace(got.Reason) == "" {
			t.Fatalf("Deliver(%+v) = %+v", req, got)
		}
	}
}
