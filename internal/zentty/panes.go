// Package zentty tracks local Agent Office sessions that live in Zentty panes.
// Pane tokens stay on disk under the owning user's private office home.
package zentty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	DirName        = "panes"
	ProbeTimeout   = 2 * time.Second
	StaleAfter     = 24 * time.Hour
	DefaultCLIPath = "/Applications/Zentty.app/Contents/Resources/bin/shared/zentty"
)

var (
	paneIDPattern   = regexp.MustCompile(`^pn_[0-9a-f-]{36}$`)
	tokenPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	worklanePattern = regexp.MustCompile(`^wl_[0-9a-f-]{36}$`)
	sessionPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_-]{0,199}$`)
)

// PaneSource supplies pane metadata from the server database or signed API.
// When configured, pane helpers never read or write the legacy panes directory.
type PaneSource struct {
	Get    func(string) (PaneRecord, bool, error)
	List   func() ([]PaneRecord, error)
	Put    func(PaneRecord) error
	Delete func(string) error
}

var paneSourceState struct {
	sync.RWMutex
	source *PaneSource
}

func SetPaneSource(source *PaneSource) {
	paneSourceState.Lock()
	paneSourceState.source = source
	paneSourceState.Unlock()
}

func currentPaneSource() *PaneSource {
	paneSourceState.RLock()
	defer paneSourceState.RUnlock()
	return paneSourceState.source
}

// PaneRecord is private local metadata. Token must never be sent to the server
// or logged; LivePanes only returns session ID -> pane ID.
type PaneRecord struct {
	SessionID  string    `json:"sessionId"`
	Tool       string    `json:"tool"`
	PaneID     string    `json:"paneId"`
	Token      string    `json:"token"`
	Socket     string    `json:"socket"`
	WorklaneID string    `json:"worklaneId,omitempty"`
	CLI        string    `json:"cli,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// SessionFileName returns the sole canonical filename mapping used by writers
// and readers. Escaping underscore as well as colon makes the mapping injective.
func SessionFileName(sessionID string) (string, error) {
	if !sessionPattern.MatchString(sessionID) || strings.Contains(sessionID, "..") || strings.ContainsAny(sessionID, `/\\`) {
		return "", errors.New("invalid session id")
	}
	name := strings.NewReplacer("_", "__", ":", "_c").Replace(sessionID)
	return name + ".json", nil
}

// WritePane writes a validated pane record privately and atomically. If the
// pane mapping is unchanged, it preserves the file and its modification time.
func WritePane(officeHome string, record PaneRecord) error {
	if err := validateRecord(record); err != nil {
		return err
	}
	if source := currentPaneSource(); source != nil {
		if source.Put == nil {
			return errors.New("pane store unavailable")
		}
		return source.Put(record)
	}
	name, err := SessionFileName(record.SessionID)
	if err != nil {
		return err
	}
	dir := filepath.Join(officeHome, DirName)
	if err := rejectSymlink(officeHome); err != nil {
		return err
	}
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if old, err := readPane(path); err == nil && sameMapping(old, record) {
		return nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	record.UpdatedAt = time.Now().UTC()
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return writePrivateAtomic(path, data)
}

// RemovePane deletes one session's record, ignoring a record that is already gone.
func RemovePane(officeHome, sessionID string) error {
	if source := currentPaneSource(); source != nil {
		if source.Delete == nil {
			return errors.New("pane store unavailable")
		}
		return source.Delete(sessionID)
	}
	name, err := SessionFileName(sessionID)
	if err != nil {
		return err
	}
	dir := filepath.Join(officeHome, DirName)
	if err := rejectSymlink(officeHome); err != nil {
		return err
	}
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if err := rejectSymlink(path); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RecordFromEnv validates Zentty hook metadata and saves it. All environment,
// validation, and filesystem errors are intentionally left for callers to ignore.
func RecordFromEnv(officeHome, sessionID, tool string) error {
	record := PaneRecord{
		SessionID:  sessionID,
		Tool:       tool,
		PaneID:     os.Getenv("ZENTTY_PANE_ID"),
		Token:      os.Getenv("ZENTTY_PANE_TOKEN"),
		Socket:     os.Getenv("ZENTTY_INSTANCE_SOCKET"),
		WorklaneID: os.Getenv("ZENTTY_WORKLANE_ID"),
		CLI:        os.Getenv("ZENTTY_CLI_BIN"),
	}
	if err := validateRecord(record); err != nil {
		return err
	}
	return WritePane(officeHome, record)
}

// FindPaneRecord returns validated private metadata for the named local session.
func FindPaneRecord(officeHome, sessionID string) (PaneRecord, bool) {
	record, ok, _ := LookupPaneRecord(officeHome, sessionID)
	return record, ok
}

// LookupPaneRecord preserves API errors for command paths.
func LookupPaneRecord(officeHome, sessionID string) (PaneRecord, bool, error) {
	if source := currentPaneSource(); source != nil {
		if source.Get == nil {
			return PaneRecord{}, false, errors.New("pane store unavailable")
		}
		return source.Get(sessionID)
	}
	name, err := SessionFileName(sessionID)
	if err != nil || rejectSymlink(officeHome) != nil {
		return PaneRecord{}, false, nil
	}
	dir := filepath.Join(officeHome, DirName)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return PaneRecord{}, false, nil
	}
	if runtime.GOOS != "windows" {
		if sys, ok := info.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
			return PaneRecord{}, false, nil
		}
	}
	record, err := readPane(filepath.Join(dir, name))
	if err != nil || record.SessionID != sessionID || validateRecord(record) != nil {
		return PaneRecord{}, false, nil
	}
	return record, true, nil
}

// ReadPaneRecords returns validated private pane records for local instance discovery.
// Callers must keep control tokens in memory and must not expose or log them.
func ReadPaneRecords(panesDir string) []PaneRecord {
	if source := currentPaneSource(); source != nil {
		if source.List == nil {
			return nil
		}
		records, err := source.List()
		if err != nil {
			return nil
		}
		return records
	}
	if rejectSymlink(panesDir) != nil {
		return nil
	}
	info, err := os.Lstat(panesDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm()&0o077 != 0 {
			return nil
		}
		if sys, ok := info.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
			return nil
		}
	}
	entries, err := os.ReadDir(panesDir)
	if err != nil {
		return nil
	}
	var records []PaneRecord
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		record, err := readPane(filepath.Join(panesDir, entry.Name()))
		if err != nil {
			continue
		}
		name, err := SessionFileName(record.SessionID)
		if err == nil && name == entry.Name() && validateRecord(record) == nil {
			records = append(records, record)
		}
	}
	return records
}

// LivePanes returns local sessions whose recorded pane is still present. Each
// distinct socket is probed once with an argv-based command and a short timeout.
func LivePanes(ctx context.Context, panesDir string) map[string]string {
	return livePanesFromRecords(ctx, ReadPaneRecords(panesDir), filepath.Dir(panesDir))
}

// LivePanesFromRecords verifies database/API pane records against live Zentty panes.
func LivePanesFromRecords(ctx context.Context, records []PaneRecord) map[string]string {
	return livePanesFromRecords(ctx, records, "")
}

func livePanesFromRecords(ctx context.Context, records []PaneRecord, officeHome string) map[string]string {
	live := make(map[string]string)
	if ctx == nil {
		ctx = context.Background()
	}
	type socketGroup struct {
		cli     string
		records []PaneRecord
	}
	groups := make(map[string]*socketGroup)
	for _, record := range records {
		group := groups[record.Socket]
		if group == nil {
			cli := record.CLI
			if cli == "" {
				cli = DefaultCLIPath
			}
			group = &socketGroup{cli: cli}
			groups[record.Socket] = group
		}
		group.records = append(group.records, record)
	}
	for socket, group := range groups {
		if _, err := os.Stat(socket); errors.Is(err, os.ErrNotExist) {
			for _, record := range group.records {
				if time.Since(record.UpdatedAt) > StaleAfter {
					_ = RemovePane(officeHome, record.SessionID)
				}
			}
			continue
		}
		panes, ok := listPanes(ctx, group.cli, socket)
		if !ok {
			continue
		}
		for _, record := range group.records {
			if panes[record.PaneID] {
				live[record.SessionID] = record.PaneID
				continue
			}
			if time.Since(record.UpdatedAt) > StaleAfter {
				_ = RemovePane(officeHome, record.SessionID)
			}
		}
	}
	return live
}

func listPanes(parent context.Context, cli, socket string) (map[string]bool, bool) {
	if !filepath.IsAbs(cli) || filepath.Base(cli) != "zentty" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(parent, ProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "list", "panes", "--json")
	cmd.Env = CommandEnv(socket)
	output, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	var entries []struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(output, &entries) != nil || entries == nil {
		return nil, false
	}
	panes := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.ID != "" {
			panes[entry.ID] = true
		}
	}
	return panes, true
}

func envWithSocket(env []string, socket string) []string {
	result := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, "ZENTTY_INSTANCE_SOCKET=") &&
			!strings.HasPrefix(item, "ZENTTY_PANE_TOKEN=") &&
			!strings.HasPrefix(item, "ZENTTY_PANE_ID=") {
			result = append(result, item)
		}
	}
	return append(result, "ZENTTY_INSTANCE_SOCKET="+socket)
}

// CommandEnv returns a copy of the current environment pinned to socket without pane secrets.
func CommandEnv(socket string) []string { return envWithSocket(os.Environ(), socket) }

func validateRecord(record PaneRecord) error {
	if _, err := SessionFileName(record.SessionID); err != nil {
		return err
	}
	if record.Tool != "claude" && record.Tool != "codex" && record.Tool != "antigravity" {
		return errors.New("invalid tool")
	}
	if !paneIDPattern.MatchString(record.PaneID) || !tokenPattern.MatchString(record.Token) {
		return errors.New("invalid Zentty pane credentials")
	}
	if record.WorklaneID != "" && !worklanePattern.MatchString(record.WorklaneID) {
		return errors.New("invalid Zentty worklane id")
	}
	if !filepath.IsAbs(record.Socket) || filepath.Base(record.Socket) != "zentty.sock" || hasDotDot(record.Socket) {
		return errors.New("invalid Zentty socket path")
	}
	if record.CLI != "" && (!filepath.IsAbs(record.CLI) || filepath.Base(record.CLI) != "zentty" || hasDotDot(record.CLI)) {
		return errors.New("invalid Zentty CLI path")
	}
	return nil
}

// ValidatePaneRecord validates metadata received from a hook or API caller.
func ValidatePaneRecord(record PaneRecord) error { return validateRecord(record) }

func hasDotDot(path string) bool {
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return true
		}
	}
	return false
}

func sameMapping(a, b PaneRecord) bool {
	return a.SessionID == b.SessionID && a.Tool == b.Tool && a.PaneID == b.PaneID && a.Token == b.Token && a.Socket == b.Socket && a.WorklaneID == b.WorklaneID && a.CLI == b.CLI
}

func readPane(path string) (PaneRecord, error) {
	flags := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NOFOLLOW
	}
	file, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return PaneRecord{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return PaneRecord{}, err
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return PaneRecord{}, errors.New("insecure pane record")
	}
	if runtime.GOOS != "windows" {
		if sys, ok := info.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
			return PaneRecord{}, errors.New("pane record owner mismatch")
		}
	}
	data, err := io.ReadAll(io.LimitReader(file, 16*1024))
	if err != nil {
		return PaneRecord{}, err
	}
	var record PaneRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return PaneRecord{}, err
	}
	if record.UpdatedAt.IsZero() {
		return PaneRecord{}, errors.New("missing update time")
	}
	return record, nil
}

func ensurePrivateDir(dir string) error {
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

func rejectSymlink(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink", path)
	}
	return nil
}

func writePrivateAtomic(path string, data []byte) error {
	if err := rejectSymlink(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".pane-*.tmp")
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
	if err := os.Chmod(tmpName, 0o600); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}
