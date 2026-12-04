//go:build !linux

package sysinstall

import "takt.now/takt/internal/paths"

// Repair has nothing to put back outside Linux: a Mac's update runs the
// installer as root (takt system update), which writes its rules again.
func Repair(paths.System) (changed, notes []string) { return nil, nil }
