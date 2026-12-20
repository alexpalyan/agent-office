package transcript

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const GeminiTailBytes = 1 << 20

// GeminiSessionMetadata reads optional identifiers from the JSONL header.
// It returns only the two fields needed to synthesize Gemini's idle hook.
func GeminiSessionMetadata(path, userHome string) (sessionID, cwd string) {
	if !IsGeminiSessionPath(path, userHome) {
		return "", ""
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, 64<<10))
	scanner.Buffer(make([]byte, 1024), 64<<10)
	if !scanner.Scan() {
		return "", ""
	}
	var header struct {
		Kind      string `json:"kind"`
		SessionID string `json:"sessionId"`
		CWD       string `json:"cwd"`
	}
	if json.Unmarshal(scanner.Bytes(), &header) != nil || header.Kind != "main" {
		return geminiSessionIDFromFilename(path), ""
	}
	if header.SessionID == "" {
		header.SessionID = geminiSessionIDFromFilename(path)
	}
	return header.SessionID, header.CWD
}

func geminiSessionIDFromFilename(path string) string {
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "session-"), ".jsonl")
	if name == filepath.Base(path) {
		return ""
	}
	if i := strings.LastIndexByte(name, '-'); i >= 0 && i+1 < len(name) {
		return name[i+1:]
	}
	return ""
}

// IsGeminiSessionPath accepts only regular session JSONL files in the Gemini
// CLI tmp/<project>/chats directory, with no symlink in that path.
func IsGeminiSessionPath(path, userHome string) bool {
	if !filepath.IsAbs(path) || !filepath.IsAbs(userHome) || filepath.Clean(path) != path {
		return false
	}
	root := filepath.Join(userHome, ".gemini", "tmp")
	rel, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || rel == "." {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 3 || parts[0] == "" || parts[1] != "chats" {
		return false
	}
	name := parts[2]
	if !strings.HasPrefix(name, "session-") || !strings.HasSuffix(name, ".jsonl") || len(name) <= len("session-.jsonl") {
		return false
	}
	current := userHome
	for i, part := range []string{".gemini", "tmp", parts[0], parts[1], parts[2]} {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if i < 4 && !info.IsDir() {
			return false
		}
		if i == 4 && !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// ReadGeminiSessionTail reads at most one MiB after revalidating the path and
// refusing a final-component symlink. The returned bytes may begin mid-line.
func ReadGeminiSessionTail(path, userHome string) ([]byte, time.Time, bool) {
	if !IsGeminiSessionPath(path, userHome) {
		return nil, time.Time{}, false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, time.Time{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, time.Time{}, false
	}
	start := int64(0)
	if info.Size() > GeminiTailBytes {
		start = info.Size() - GeminiTailBytes
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, time.Time{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, GeminiTailBytes))
	if err != nil {
		return nil, time.Time{}, false
	}
	if start > 0 {
		var previous [1]byte
		_, _ = f.ReadAt(previous[:], start-1)
		if previous[0] != '\n' {
			firstLineEnd := strings.IndexByte(string(raw), '\n')
			if firstLineEnd < 0 {
				return []byte{}, info.ModTime(), true
			}
			raw = raw[firstLineEnd+1:]
		}
	}
	return raw, info.ModTime(), true
}
