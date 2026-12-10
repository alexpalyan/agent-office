package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const BackupSuffix = ".agent-office.bak"

// Paths holds resolved config paths for all supported tools.
type Paths struct {
	HomeDir        string
	OfficeHome     string
	ClaudeSettings string
	CodexHooks     string
	GeminiSettings string
	AgyHooks       string
	AgySettings    string
}

// ResolvePaths computes config file paths from environment variables (or os.UserHomeDir).
func ResolvePaths() Paths {
	home := os.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	officeHome := os.Getenv("AGENT_OFFICE_HOME")
	if officeHome == "" && home != "" {
		officeHome = filepath.Join(home, ".agent-office")
	}
	claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if claudeDir == "" && home != "" {
		claudeDir = filepath.Join(home, ".claude")
	}
	codexDir := os.Getenv("CODEX_HOME")
	if codexDir == "" && home != "" {
		codexDir = filepath.Join(home, ".codex")
	}
	return Paths{
		HomeDir:        home,
		OfficeHome:     officeHome,
		ClaudeSettings: filepath.Join(claudeDir, "settings.json"),
		CodexHooks:     filepath.Join(codexDir, "hooks.json"),
		GeminiSettings: filepath.Join(home, ".gemini", "settings.json"),
		AgyHooks:       filepath.Join(home, ".gemini", "config", "hooks.json"),
		AgySettings:    filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"),
	}
}

// Options controls install/uninstall behavior.
type Options struct {
	BinPath        string
	DryRun         bool
	NoStatusLine   bool
	StatusLineOnly bool
}

// Result summarizes what an install/uninstall operation changed (or would change in DryRun).
type Result struct {
	Tool    string
	File    string
	Changed bool
	Changes []string
	Notes   []string
}

// InstalledBinPath returns the fallback copy path under officeHome (<home>/bin/agent-office).
func InstalledBinPath(officeHome string) string {
	return filepath.Join(officeHome, "bin", "agent-office")
}

// ResolveBinaryOptions configures how ResolveHookBinary picks the binary path for hooks and LaunchAgent.
type ResolveBinaryOptions struct {
	BinPathFlag string
	ForceCopy   bool
	OfficeHome  string
	ExePath     string
	LookPath    func(string) (string, error)
}

// ResolveHookBinary chooses the binary path for hook commands and LaunchAgent:
//  1. --bin-path <p>: use p verbatim (Abs without EvalSymlinks); must exist and be executable; no copy.
//  2. --copy: copy to <OfficeHome>/bin/agent-office.
//  3. LookPath("agent-office"): if absolute, not under TempDir or go-build cache, and SameFile as ExePath,
//     use the PATH path verbatim (preserving Homebrew symlinks); no copy.
//  4. Fallback: copy to <OfficeHome>/bin/agent-office.
func ResolveHookBinary(opts ResolveBinaryOptions) (path, reason string, needCopy bool, err error) {
	if opts.BinPathFlag != "" {
		abs, absErr := filepath.Abs(opts.BinPathFlag)
		if absErr != nil {
			return "", "", false, absErr
		}
		if err := checkExecutable(abs); err != nil {
			return "", "", false, fmt.Errorf("--bin-path %q: %w", abs, err)
		}
		return abs, "--bin-path", false, nil
	}

	if opts.OfficeHome == "" {
		return "", "", false, errors.New("empty office home")
	}
	fallback := InstalledBinPath(opts.OfficeHome)
	if opts.ForceCopy {
		return fallback, "--copy", true, nil
	}

	exe := opts.ExePath
	if exe == "" {
		exe, _ = os.Executable()
	}
	lp := opts.LookPath
	if lp == nil {
		lp = exec.LookPath
	}
	if exe != "" {
		if found, lookErr := lp("agent-office"); lookErr == nil && filepath.IsAbs(found) {
			if !isEphemeralBuildPath(found) {
				if foundInfo, err1 := os.Stat(found); err1 == nil {
					if exeInfo, err2 := os.Stat(exe); err2 == nil && os.SameFile(foundInfo, exeInfo) {
						return found, "found in PATH", false, nil
					}
				}
			}
		}
	}
	return fallback, "not in PATH", true, nil
}

func checkExecutable(p string) error {
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return errors.New("is a directory")
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0 {
		return errors.New("not executable")
	}
	return nil
}

func isEphemeralBuildPath(p string) bool {
	clean := filepath.Clean(p)
	if tmp := os.TempDir(); tmp != "" {
		cleanTmp := filepath.Clean(tmp)
		if clean == cleanTmp || strings.HasPrefix(clean, cleanTmp+string(filepath.Separator)) {
			return true
		}
	}
	if strings.Contains(clean, string(filepath.Separator)+"go-build") {
		return true
	}
	if goCache := os.Getenv("GOCACHE"); goCache != "" {
		cleanCache := filepath.Clean(goCache)
		if clean == cleanCache || strings.HasPrefix(clean, cleanCache+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// InstallBinary copies srcBinPath atomically to <officeHome>/bin/agent-office with 0755 mode.
// Returns (dstPath, copied, err).
func InstallBinary(srcBinPath, officeHome string) (string, bool, error) {
	if srcBinPath == "" {
		return "", false, errors.New("empty source binary path")
	}
	if officeHome == "" {
		return "", false, errors.New("empty office home")
	}
	dst := InstalledBinPath(officeHome)
	if err := assertNotSymlink(dst); err != nil {
		return dst, false, err
	}
	if srcInfo, err := os.Stat(srcBinPath); err == nil {
		if dstInfo, err2 := os.Stat(dst); err2 == nil && os.SameFile(srcInfo, dstInfo) {
			return dst, false, nil
		}
	}
	srcBytes, err := os.ReadFile(srcBinPath)
	if err != nil {
		return dst, false, err
	}
	if existing, err := os.ReadFile(dst); err == nil && bytes.Equal(existing, srcBytes) {
		if st, err := os.Stat(dst); err == nil && st.Mode().Perm() == 0o755 {
			return dst, false, nil
		}
	}
	if err := writeAtomicMode(dst, srcBytes, 0o755); err != nil {
		return dst, false, err
	}
	return dst, true, nil
}

// ExtractHookBinaries returns unique agent-office binary paths referenced in hook/statusLine commands.
func ExtractHookBinaries(rawJSON []byte) []string {
	var v any
	if json.Unmarshal(rawJSON, &v) != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	var walk func(any)
	walk = func(node any) {
		switch x := node.(type) {
		case map[string]any:
			if cmd, ok := x["command"].(string); ok && (IsOurHookCommand(cmd) || IsOurStatusCommand(cmd)) {
				for _, w := range splitShellWords(cmd) {
					if filepath.Base(w) == "agent-office" && !seen[w] {
						seen[w] = true
						out = append(out, w)
						break
					}
				}
			}
			for _, val := range x {
				walk(val)
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(v)
	return out
}

// QuoteBinPath validates and quotes binPath for shell hook commands.
func QuoteBinPath(binPath string) (string, error) {
	if binPath == "" {
		return "", errors.New("empty binary path")
	}
	abs, err := filepath.Abs(binPath)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(abs, "\"$`\\\n\r") {
		return "", fmt.Errorf("binary path %q contains characters not allowed in hook commands", abs)
	}
	return `"` + abs + `"`, nil
}

// IsOurHookCommand reports whether cmd invokes our Go binary (`hook ...`) or legacy Node/Python/sh hook scripts.
func IsOurHookCommand(cmd string) bool {
	if cmd == "" {
		return false
	}
	if strings.Contains(cmd, "agent-tracker.sh") || strings.Contains(cmd, "office-relay.py") {
		return true
	}
	return containsBinarySubcommand(cmd, "hook")
}

// IsOurStatusCommand reports whether cmd invokes our Go binary (`status-line`) or legacy `status-line.sh`.
func IsOurStatusCommand(cmd string) bool {
	if cmd == "" {
		return false
	}
	if strings.Contains(cmd, "status-line.sh") {
		return true
	}
	return containsBinarySubcommand(cmd, "status-line")
}

// IsLegacyCommand reports whether cmd still points to old sh/Python scripts.
func IsLegacyCommand(cmd string) bool {
	return strings.Contains(cmd, "agent-tracker.sh") ||
		strings.Contains(cmd, "office-relay.py") ||
		strings.Contains(cmd, "status-line.sh")
}

func containsBinarySubcommand(cmd, sub string) bool {
	fields := splitShellWords(cmd)
	for i := 0; i+1 < len(fields); i++ {
		base := filepath.Base(fields[i])
		if (base == "agent-office" || base == "claude-office") && fields[i+1] == sub {
			return true
		}
	}
	return false
}

func splitShellWords(s string) []string {
	var words []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		if c == ' ' || c == '\t' {
			if cur.Len() > 0 {
				words = append(words, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		words = append(words, cur.String())
	}
	return words
}

func assertNotSymlink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to write through it", path)
	}
	return nil
}

func readFileOptional(path string) ([]byte, bool, error) {
	if err := assertNotSymlink(path); err != nil {
		return nil, false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return data, true, nil
}

func parseJSONObject(data []byte, path string) (map[string]any, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("%s is not a valid JSON object; refusing to modify", path)
	}
	return obj, nil
}

func backupOnce(path string, original []byte) error {
	if original == nil {
		return nil
	}
	bakPath := path + BackupSuffix
	if _, err := os.Lstat(bakPath); err == nil {
		return nil
	}
	f, err := os.OpenFile(bakPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	_, wErr := f.Write(original)
	cErr := f.Close()
	if wErr != nil {
		return wErr
	}
	return cErr
}

// writeAtomic writes data to a temporary file in the same directory, fsyncs, preserves mode, and renames.
func writeAtomic(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	return writeAtomicMode(path, data, mode)
}

func writeAtomicMode(path string, data []byte, mode os.FileMode) error {
	if err := assertNotSymlink(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpName, mode); err != nil {
			cleanup()
			return err
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

func formatJSON(obj map[string]any) ([]byte, error) {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(obj); err != nil {
		return nil, err
	}
	return []byte(buf.String()), nil
}

func deepEqualJSON(a, b map[string]any) bool {
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ab) == string(bb)
}
