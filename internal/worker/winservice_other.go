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

func runService([]string) int {
	fmt.Fprintln(os.Stderr, "takt worker service is what Takt's Windows services run")
	return 2
}

func serveOS(string, <-chan struct{}) {}

// errUpdateLater is installUpdate waiting for a better moment (Windows).
var errUpdateLater = errors.New("later")

// installUpdate downloads this OS's build beside the running one and
// renames it over it, which Linux and macOS allow; the service manager
// starts it once this worker exits.
func installUpdate(exe, _ string, download func(name, dst string) error) error {
	if err := download(ownBuild(), exe+".new"); err != nil {
		return err
	}
	if err := os.Rename(exe+".new", exe); err != nil {
		_ = os.Remove(exe + ".new")
		return err
	}
	return nil
}
