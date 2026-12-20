package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeminiSessionPathRequiresPrivatePatternAndRegularFile(t *testing.T) {
	home := t.TempDir()
	path := writeGeminiSessionFixture(t, home, "session-synthetic.jsonl", "{}\n")
	if !IsGeminiSessionPath(path, home) {
		t.Fatal("accepted session fixture was rejected")
	}
	for _, invalid := range []string{
		filepath.Join(home, "outside.jsonl"),
		filepath.Join(home, ".gemini", "tmp", "project", "session-synthetic.jsonl"),
		filepath.Join(home, ".gemini", "tmp", "project", "chats", "not-session.jsonl"),
		"relative/session-synthetic.jsonl",
	} {
		if IsGeminiSessionPath(invalid, home) {
			t.Errorf("accepted invalid Gemini transcript path %q", invalid)
		}
	}
}

func TestGeminiSessionPathRejectsSymlinkComponentsAndFiles(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".gemini", "tmp")
	project := filepath.Join(root, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "session-outside.jsonl")
	if err := os.WriteFile(outside, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	chatsLink := filepath.Join(project, "chats")
	if err := os.Symlink(filepath.Dir(outside), chatsLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if IsGeminiSessionPath(filepath.Join(chatsLink, filepath.Base(outside)), home) {
		t.Fatal("accepted path through a symlinked chats directory")
	}
	if err := os.Remove(chatsLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(chatsLink, 0o700); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(chatsLink, "session-link.jsonl")
	if err := os.Symlink(outside, fileLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if IsGeminiSessionPath(fileLink, home) {
		t.Fatal("accepted a symlinked session file")
	}
}

func TestReadGeminiSessionTailBoundsBytesAndDropsPartialFirstLine(t *testing.T) {
	home := t.TempDir()
	large := strings.Repeat("x", GeminiTailBytes+128)
	validRow := `{"id":"final-fixture","type":"gemini","content":"bounded"}` + "\n"
	path := writeGeminiSessionFixture(t, home, "session-tail.jsonl", large+"\n"+validRow)
	raw, _, ok := ReadGeminiSessionTail(path, home)
	if !ok {
		t.Fatal("failed to read bounded transcript tail")
	}
	if len(raw) > GeminiTailBytes || !strings.Contains(string(raw), validRow) || strings.HasPrefix(string(raw), "x") {
		t.Fatalf("unexpected tail length/content prefix: bytes=%d prefix=%q", len(raw), string(raw[:min(24, len(raw))]))
	}
}

func writeGeminiSessionFixture(t *testing.T, home, name, content string) string {
	t.Helper()
	dir := filepath.Join(home, ".gemini", "tmp", "synthetic-project", "chats")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
