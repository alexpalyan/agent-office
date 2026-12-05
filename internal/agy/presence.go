package agy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	SessionPrefix       = "antigravity:"
	PresenceGrace       = 60 * time.Second
	DefaultProbeTimeout = 2 * time.Second
)

// ConversationID strips "antigravity:" and validates that the id is a single safe path segment.
func ConversationID(sessionID string) string {
	if !strings.HasPrefix(sessionID, SessionPrefix) {
		return ""
	}
	id := strings.TrimPrefix(sessionID, SessionPrefix)
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) || strings.ContainsRune(id, 0) {
		return ""
	}
	return id
}

// LockPath returns <dir>/<id>.lock if id is a safe path segment.
func LockPath(dir, id string) string {
	if dir == "" || id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) || strings.ContainsRune(id, 0) {
		return ""
	}
	return filepath.Join(dir, id+".lock")
}

// ParseLsofOutput parses `lsof -Fpcn` output and returns the subset of ids whose
// `<id>.lock` file is held open by a process whose command name is `agy`.
func ParseLsofOutput(stdout string, byLockName map[string]string) map[string]bool {
	live := make(map[string]bool)
	if stdout == "" || len(byLockName) == 0 {
		return live
	}
	cmd := ""
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		tag := line[0]
		val := line[1:]
		switch tag {
		case 'p':
			cmd = ""
		case 'c':
			cmd = val
		case 'n':
			if cmd == "agy" {
				if id, ok := byLockName[filepath.Base(val)]; ok {
					live[id] = true
				}
			}
		}
	}
	return live
}

// PresenceSource abstracts probing which antigravity sessions are still alive.
type PresenceSource interface {
	LiveIDs(ctx context.Context, ids []string, timeout time.Duration) (map[string]bool, bool)
}

// LocalPresenceSource probes local ~/.gemini/antigravity-cli/presence/*.lock files via lsof.
type LocalPresenceSource struct {
	Dir string
}

// LiveIDs probes local lock files under Dir.
func (s LocalPresenceSource) LiveIDs(ctx context.Context, ids []string, timeout time.Duration) (map[string]bool, bool) {
	return LiveIDs(ctx, s.Dir, ids, timeout)
}

// LiveIDs probes which of ids have their `<id>.lock` file held open by `agy` via
// `lsof -Fpcn -- <paths>` with a 2s timeout. Lock files are never opened.
// Returns (liveSet, ok) where ok=false on timeout or unexpected lsof failure.
func LiveIDs(ctx context.Context, dir string, ids []string, timeout time.Duration) (map[string]bool, bool) {
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}
	byLockName := make(map[string]string)
	var paths []string
	for _, id := range ids {
		p := LockPath(dir, id)
		lockName := id + ".lock"
		if p == "" || byLockName[lockName] != "" {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			continue
		}
		byLockName[lockName] = id
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return map[string]bool{}, true
	}

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := append([]string{"-Fpcn", "--"}, paths...)
	cmd := exec.CommandContext(probeCtx, "lsof", args...)
	out, err := cmd.Output()
	if err != nil {
		if probeCtx.Err() != nil {
			return nil, false
		}
		// lsof exits 1 when one or more queried files have no open descriptors.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return ParseLsofOutput(string(out), byLockName), true
		}
		return nil, false
	}
	return ParseLsofOutput(string(out), byLockName), true
}
