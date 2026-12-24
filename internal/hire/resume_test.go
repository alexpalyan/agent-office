package hire

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveResumeSessionCWDFromAgentData(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	id := "01234567-89ab-cdef-0123-456789abcdef"
	cwd := t.TempDir()
	claudeDir := filepath.Join(root, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	claudePath := filepath.Join(claudeDir, "projects", "-tmp-project", id+".jsonl")
	writeResumeFixture(t, claudePath, `{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hello"}}`)
	if got, err := ResolveResumeSession("claude", "claude:"+id); err != nil || got != cwd {
		t.Fatalf("Claude cwd=%q err=%v", got, err)
	}

	codexPath := filepath.Join(root, ".codex", "sessions", "2026", "01", "rollout-2026-01-01T00-00-00-"+id+".jsonl")
	writeResumeFixture(t, codexPath, `{"type":"session_meta","payload":{"id":"`+id+`","cwd":"`+cwd+`"}}`)
	if got, err := ResolveResumeSession("codex", "codex:"+id); err != nil || got != cwd {
		t.Fatalf("Codex cwd=%q err=%v", got, err)
	}

	agyPath := filepath.Join(root, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs", "transcript.jsonl")
	writeResumeFixture(t, agyPath, `{"workspacePaths":["`+cwd+`"]}`)
	if got, err := ResolveResumeSession("agy", "antigravity:"+id); err != nil || got != cwd {
		t.Fatalf("agy cwd=%q err=%v", got, err)
	}
}

func TestResolveResumeWorkingDirectoryChecksMatchAndUnknown(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	claudeDir := filepath.Join(root, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	id := "01234567-89ab-cdef-0123-456789abcdef"
	sessionCWD := t.TempDir()
	otherCWD := t.TempDir()
	path := filepath.Join(claudeDir, "projects", "project", id+".jsonl")
	writeResumeFixture(t, path, `{"cwd":"`+sessionCWD+`"}`)
	resolvedCWD, _ := filepath.EvalSymlinks(sessionCWD)
	if got, err := ResolveResumeWorkingDirectory("claude", "claude:"+id, sessionCWD, otherCWD); err != nil || got != resolvedCWD {
		t.Fatalf("matching cwd=%q err=%v", got, err)
	}
	if _, err := ResolveResumeWorkingDirectory("claude", "claude:"+id, otherCWD, otherCWD); err == nil || err.Error() != "resume-cwd-mismatch" {
		t.Fatalf("mismatched cwd error=%v", err)
	}
	if _, err := ResolveResumeWorkingDirectory("claude", "claude:abcdefabcdefabcdefabcdef", "", otherCWD); err == nil || err.Error() != "unknown-session" {
		t.Fatalf("unknown session error=%v", err)
	}
}

func writeResumeFixture(t *testing.T, path, line string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
