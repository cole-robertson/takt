//go:build !linux

package worker

import (
	"fmt"
	"os"
	"testing"
)

// Desktop mode's live weights are Linux's: macOS and Windows run jobs in
// VMs and keep Desktop mode's cores and memory free, which needs nothing
// applied on the machine.

func desktopHostSafe() bool { return !testing.Testing() }

func applyDesktopOS(bool) []string { return nil }

func containerCgroupParent() string { return "" }

func setContainersSlice(bool) string { return "" }

func containersSliceInstalled() bool { return false }

func containersNeedSetup() bool { return false }

// RunSetupDesktop is `takt machine setup-desktop`, which only Linux needs.
func RunSetupDesktop([]string) int {
	fmt.Fprintln(os.Stderr, "takt machine setup-desktop: only Linux needs it; here Desktop mode keeps its cores and memory free and jobs run in VMs")
	return 0
}
