//go:build !windows

package worker

import (
	"fmt"
	"io"
)

// WindowsSetupPlan is a Windows machine's (winprep_windows.go).
func WindowsSetupPlan(system bool) (items, skip []string, restart bool) { return nil, nil, false }

// WindowsRestartPending is a Windows machine's (winprep_windows.go).
func WindowsRestartPending() bool { return false }

// PublicNetworks is a Windows machine's (winprep_windows.go).
func PublicNetworks() []string { return nil }

// WSLMissing is a Windows machine's (winprep_windows.go).
func WSLMissing() bool { return false }

// PrepareWindows is a Windows machine's setup (winprep_windows.go).
func PrepareWindows(out io.Writer) bool {
	fmt.Fprintln(out, "takt: this sets up Windows machines only")
	return false
}
