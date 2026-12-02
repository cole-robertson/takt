//go:build !windows

package worker

// Only a Windows worker holds its machine awake against a closed lid
// (lid_windows.go). A Linux worker holds no inhibitor (and logind ignores
// them for the lid by default, LidSwitchIgnoreInhibited), and a Mac's
// `caffeinate -i` only holds off idle sleep, never a closed lid's.

func lidSleeps() bool { return false }

func lidChanges() <-chan bool { return nil }
