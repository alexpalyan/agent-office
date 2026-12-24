package hire

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func writeRoleTemp(role string) (string, error) {
	if strings.TrimSpace(role) == "" {
		return "", errors.New("invalid role file")
	}
	f, err := os.CreateTemp("", "agent-office-role-*.md")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err = f.Chmod(0o600); err == nil {
		_, err = f.WriteString(role + "\n")
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func Cleanup(homeDir string, now time.Time) error {
	return cleanupOldBinDirs(filepath.Join(homeDir, "hire", "bin"), now)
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
