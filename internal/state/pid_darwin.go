//go:build darwin

package state

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// ProcessAlive checks whether pid exists using kill(pid, 0) only.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ProcessStartTimeMs returns the process start time in Unix milliseconds via sysctl.
func ProcessStartTimeMs(pid int) (int64, bool) {
	if pid <= 0 {
		return 0, false
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || kp == nil {
		return 0, false
	}
	sec := int64(kp.Proc.P_starttime.Sec)
	usec := int64(kp.Proc.P_starttime.Usec)
	if sec <= 0 {
		return 0, false
	}
	return sec*1000 + usec/1000, true
}

// ProcessMatches verifies pid is alive (kill(pid, 0)) and, when expectedStartMs > 0,
// confirms via sysctl that its start time matches (preventing PID reuse false positives).
func ProcessMatches(pid int, expectedStartMs int64) bool {
	if !ProcessAlive(pid) {
		return false
	}
	if expectedStartMs > 0 {
		if actual, ok := ProcessStartTimeMs(pid); ok {
			diff := actual - expectedStartMs
			if diff < 0 {
				diff = -diff
			}
			if diff > 2000 {
				return false
			}
		}
	}
	return true
}
