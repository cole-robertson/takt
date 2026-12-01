//go:build !windows

package coord

import (
	"errors"
	"syscall"
)

// processAlive says whether pid runs. On a system install the coordinator
// runs as its own account and its submitters as people: a process it may
// not signal (EPERM) still runs.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
