package chat

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/alexpalyan/agent-office/internal/auth"
)

const InterruptMarkerDirName = "interrupt-queue"

// InterruptMarkerPath returns the private marker path for one session.
func InterruptMarkerPath(homeDir, sessionID string) (string, bool) {
	name := MarkerFileName(sessionID)
	if name == "" || homeDir == "" {
		return "", false
	}
	dir := filepath.Join(homeDir, InterruptMarkerDirName)
	path := filepath.Join(dir, name)
	return path, filepath.Dir(path) == dir
}

// WriteInterruptMarker creates a private, empty marker without following links.
func WriteInterruptMarker(homeDir, sessionID string) error {
	path, ok := InterruptMarkerPath(homeDir, sessionID)
	if !ok {
		return errors.New("invalid interrupt marker session")
	}
	if err := auth.EnsureDirPrivate(filepath.Dir(path)); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// HasInterruptMarker reports whether a regular marker exists for sessionID.
func HasInterruptMarker(homeDir, sessionID string) bool {
	path, ok := InterruptMarkerPath(homeDir, sessionID)
	if !ok {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// ClaimInterruptMarker atomically removes the marker and reports whether it was claimed.
func ClaimInterruptMarker(homeDir, sessionID string) bool {
	path, ok := InterruptMarkerPath(homeDir, sessionID)
	if !ok {
		return false
	}
	if err := os.Remove(path); err != nil {
		return false
	}
	return true
}

// RemoveInterruptMarker removes a pending marker, ignoring a missing file.
func RemoveInterruptMarker(homeDir, sessionID string) error {
	path, ok := InterruptMarkerPath(homeDir, sessionID)
	if !ok {
		return errors.New("invalid interrupt marker session")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ClearInterruptMarkers clears pending markers on server startup; no prior
// in-flight UI request can still be waiting after a process restart.
func ClearInterruptMarkers(homeDir string) {
	dir := filepath.Join(homeDir, InterruptMarkerDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() && markerFileRe.MatchString(entry.Name()) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
