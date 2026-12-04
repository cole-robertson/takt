//go:build !windows

package main

import "errors"

// runWindowsSystemUninstall is a Windows machine's (uninstall_windows.go).
func runWindowsSystemUninstall(script, spareTo string) error {
	return errors.New("only on Windows")
}

// removeFromUserPath is a Windows machine's (uninstall_windows.go).
func removeFromUserPath(string) {}
