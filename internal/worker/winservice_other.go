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

func runSupervise([]string) int {
	fmt.Fprintln(os.Stderr, "takt worker supervise runs Takt's services on Windows")
	return 2
}

func serveOS(string, <-chan struct{}) {}

// finishUpdate puts the downloaded build over the running one, which Linux
// and macOS allow; the service manager starts it.
func finishUpdate(exe string, _ func(name, dst string) error) error {
	return os.Rename(exe+".new", exe)
}
