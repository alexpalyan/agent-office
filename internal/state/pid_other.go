//go:build !darwin

package state

import (
	"errors"
	"syscall"
)

// ProcessAlive checks whether pid exists using kill(pid, 0) only.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ProcessStartTimeMs is unavailable on non-darwin platforms.
func ProcessStartTimeMs(int) (int64, bool) {
	return 0, false
}

// ProcessMatches checks whether pid is alive using kill(pid, 0).
func ProcessMatches(pid int, _ int64) bool {
	return ProcessAlive(pid)
}
