package hire

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func ConsumeLaunch(homeDir, id string, now time.Time) (launchFile, error) {
	if !launchIDPattern.MatchString(id) {
		return launchFile{}, errors.New("invalid launch id")
	}
	path := filepath.Join(homeDir, "hire", id+".json")
	f, err := openPrivateRegular(path)
	if err != nil {
		return launchFile{}, err
	}
	data, readErr := io.ReadAll(io.LimitReader(f, 32*1024+1))
	closeErr := f.Close()
	removeErr := os.Remove(path)
	if readErr != nil {
		return launchFile{}, readErr
	}
	if closeErr != nil {
		return launchFile{}, closeErr
	}
	if removeErr != nil {
		return launchFile{}, removeErr
	}
	if len(data) > 32*1024 {
		return launchFile{}, errors.New("launch file too large")
	}
	var launch launchFile
	if err := json.Unmarshal(data, &launch); err != nil {
		return launchFile{}, err
	}
	if launch.CreatedAt.IsZero() || now.Sub(launch.CreatedAt) < 0 || now.Sub(launch.CreatedAt) > launchTTL {
		return launchFile{}, errors.New("launch file expired")
	}
	if len([]rune(launch.Task)) > MaxTaskRunes || strings.IndexByte(launch.Task, 0) >= 0 {
		return launchFile{}, errors.New("invalid task")
	}
	_, ok := findSpec(launch.Agent)
	if !ok || !modelIDRE.MatchString(launch.Model) || strings.TrimSpace(launch.Role) == "" {
		return launchFile{}, errors.New("invalid launch data")
	}
	return launch, nil
}

// ConsumeLocalLaunch reads and removes a local CLI launch while preserving cwd/title.
func ConsumeLocalLaunch(homeDir, id string, now time.Time) (launchFile, error) {
	launch, err := ConsumeLaunch(homeDir, id, now)
	if err != nil {
		return launchFile{}, err
	}
	return launch, nil
}

func writeLocalLaunch(homeDir, id string, launch launchFile) error {
	if !launchIDPattern.MatchString(id) {
		return errors.New("invalid launch id")
	}
	dir := filepath.Join(homeDir, "hire")
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	data, err := json.Marshal(launch)
	if err != nil {
		return err
	}
	return writePrivateAtomic(filepath.Join(dir, id+".json"), data)
}

func writeReady(homeDir, id, paneID string) error {
	if !launchIDPattern.MatchString(id) || !paneIDRE.MatchString(paneID) {
		return errors.New("invalid pane identity")
	}
	dir := filepath.Join(homeDir, "hire")
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	return writePrivateAtomic(filepath.Join(dir, id+".ready"), []byte(paneID+"\n"))
}

func WriteRoleFile(homeDir, id, role string) (string, error) {
	if !launchIDPattern.MatchString(id) || strings.TrimSpace(role) == "" {
		return "", errors.New("invalid role file")
	}
	dir := filepath.Join(homeDir, "hire", "roles")
	if err := ensurePrivateDir(dir); err != nil {
		return "", err
	}
	path := filepath.Join(dir, id+".md")
	if err := writePrivateAtomic(path, []byte(role+"\n")); err != nil {
		return "", err
	}
	return path, nil
}

func Cleanup(homeDir string, now time.Time) error {
	dir := filepath.Join(homeDir, "hire")
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".ready") && launchIDPattern.MatchString(strings.TrimSuffix(entry.Name(), ".ready")) {
			removeOlderThan(filepath.Join(dir, entry.Name()), now.Add(-launchTTL))
			continue
		}
		if entry.IsDir() {
			if entry.Name() == "roles" {
				_ = cleanupOldFiles(filepath.Join(dir, entry.Name()), now)
			} else if entry.Name() == "bin" {
				_ = cleanupOldBinDirs(filepath.Join(dir, entry.Name()), now)
			}
			continue
		}
		if !launchIDPattern.MatchString(strings.TrimSuffix(entry.Name(), ".json")) || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		removeOlderThan(filepath.Join(dir, entry.Name()), now.Add(-24*time.Hour))
	}
	return nil
}

func cleanupOldBinDirs(dir string, now time.Time) error {
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !launchIDPattern.MatchString(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(path)
		if err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 && info.ModTime().Before(now.Add(-24*time.Hour)) {
			_ = os.RemoveAll(path)
		}
	}
	return nil
}

func cleanupOldFiles(dir string, now time.Time) error {
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		removeOlderThan(filepath.Join(dir, entry.Name()), now.Add(-24*time.Hour))
	}
	return nil
}

func removeOlderThan(path string, cutoff time.Time) {
	info, err := os.Lstat(path)
	if err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
		_ = os.Remove(path)
	}
}

func openPrivateRegular(path string) (*os.File, error) {
	flags := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.New("not a regular private file")
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm()&0o077 != 0 {
			_ = f.Close()
			return nil, errors.New("insecure file permissions")
		}
		if sys, ok := info.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
			_ = f.Close()
			return nil, errors.New("file owner mismatch")
		}
	}
	return f, nil
}

func ensurePrivateDir(dir string) error {
	if err := rejectSymlink(filepath.Dir(dir)); err != nil {
		return err
	}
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
		return errors.New("refusing symlink")
	}
	return nil
}

func writePrivateAtomic(path string, data []byte) error {
	if err := rejectSymlink(path); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hire-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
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
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		cleanup()
		return err
	}
	return os.Rename(tmpPath, path)
}
