//go:build !darwin

package sysinstall

import (
	"errors"
	"runtime"
)

// MoveToUser moves a system install back to a per-user one: built for a
// Mac, where macOS VMs need it.
func MoveToUser(string, func(string)) (bool, error) {
	return false, errors.New("moving the system install back to a per-user one is built for Macs; on " + runtime.GOOS + ": sudo takt uninstall, then takt setup --user (a new worker key and name)")
}
