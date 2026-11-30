//go:build !windows

package worker

import (
	"errors"
	"fmt"
	"os"
)

// The worker service is a Scheduled Task on Windows only (winservice.go).

func installWindowsService(string) error {
	return errors.New("the Scheduled Task worker service is for Windows")
}

func uninstallWindowsService(string) {}

func runSupervise() int {
	fmt.Fprintln(os.Stderr, "takt worker supervise runs the worker service on Windows")
	return 2
}

func serveOS(string, <-chan struct{}) {}

func afterSelfUpdate(string) {}

// replaceExe moves newPath over exe; a running program can be replaced.
func replaceExe(newPath, exe string) error { return os.Rename(newPath, exe) }
