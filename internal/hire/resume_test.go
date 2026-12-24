package hire

import (
	"fmt"
	"net/url"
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

	codexHome := filepath.Join(root, "custom-codex-home")
	t.Setenv("CODEX_HOME", codexHome)
	codexPath := filepath.Join(codexHome, "sessions", "2026", "01", "rollout-2026-01-01T00-00-00-"+id+".jsonl")
	writeResumeFixture(t, codexPath, `{"type":"session_meta","payload":{"id":"`+id+`","cwd":"`+cwd+`"}}`)
	if got, err := ResolveResumeSession("codex", "codex:"+id); err != nil || got != cwd {
		t.Fatalf("Codex cwd=%q err=%v", got, err)
	}

	agyPath := filepath.Join(root, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs", "transcript.jsonl")
	writeResumeFixture(t, agyPath, `{"type":"message","content":"conversation exists"}`)
	metadataPath := filepath.Join(root, ".gemini", "antigravity-cli", "cache", "conversation_metadata.json")
	workspaceURI := (&url.URL{Scheme: "file", Path: cwd}).String()
	writeResumeFixture(t, metadataPath, `{"conversations":{"`+id+`":{"summary":{"WorkspaceURIs":["https://example.invalid/workspace","`+workspaceURI+`","file:///unused"]}}}}`)
	if got, err := ResolveResumeSession("agy", "antigravity:"+id); err != nil || got != cwd {
		t.Fatalf("agy cwd=%q err=%v", got, err)
	}
}

func TestResolveCodexSessionSearchHasNoHistoryLimit(t *testing.T) {
	root := t.TempDir()
	codexHome := filepath.Join(root, "codex-home")
	t.Setenv("CODEX_HOME", codexHome)
	id := "01234567-89ab-cdef-0123-456789abcdef"
	cwd := t.TempDir()
	sessions := filepath.Join(codexHome, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20010; i++ {
		if err := os.Mkdir(filepath.Join(sessions, fmt.Sprintf("a%05d", i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(sessions, "z", "rollout-2026-01-01T00-00-00-"+id+".jsonl")
	writeResumeFixture(t, path, `{"type":"session_meta","payload":{"id":"`+id+`","cwd":"`+cwd+`"}}`)
	if got, err := ResolveResumeSession("codex", "codex:"+id); err != nil || got != cwd {
		t.Fatalf("Codex cwd=%q err=%v after long history", got, err)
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
