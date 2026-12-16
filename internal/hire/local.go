package hire

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unicode"
)

var (
	errWorkingDirectoryNotFound     = errors.New("working-directory-not-found")
	errWorkingDirectoryNotDirectory = errors.New("working-directory-not-a-directory")
	errWorkingDirectoryNotOwned     = errors.New("working-directory-not-owned")
	errWorkingDirectoryNotAbsolute  = errors.New("working-directory-not-absolute")
)

func ValidateWorkingDirectory(raw, invocationDir string) (string, error) {
	path := raw
	if path == "" {
		path = invocationDir
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if path == "~" {
			path = home
		} else {
			path = filepath.Join(home, path[2:])
		}
	}
	if !filepath.IsAbs(path) {
		return "", errWorkingDirectoryNotAbsolute
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errWorkingDirectoryNotFound
		}
		return "", errWorkingDirectoryNotFound
	}
	info, err := os.Stat(resolved)
	if os.IsNotExist(err) {
		return "", errWorkingDirectoryNotFound
	}
	if err != nil || !info.IsDir() {
		return "", errWorkingDirectoryNotDirectory
	}
	if runtime.GOOS != "windows" {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if ok && int(stat.Uid) != os.Getuid() {
			return "", errWorkingDirectoryNotOwned
		}
	}
	return resolved, nil
}

func ValidateTitle(raw string) (string, error) {
	title := strings.TrimSpace(raw)
	if len([]rune(title)) > 80 || strings.IndexFunc(title, unicode.IsControl) >= 0 || strings.HasPrefix(title, "-") {
		return "", errors.New("invalid-title")
	}
	return title, nil
}
