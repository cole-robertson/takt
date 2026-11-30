//go:build !linux

package worker

import (
	"fmt"
	"os"
	"testing"
)

// Interactive mode's live weights are Linux's: macOS and Windows run jobs in
// VMs and keep Interactive mode's cores and memory free, which needs nothing
// applied on the machine.

func interactiveHostSafe() bool { return !testing.Testing() }

func applyInteractiveOS(bool) []string { return nil }

func containerCgroupParent() string { return "" }

func setContainersSlice(bool) string { return "" }

func containersSliceInstalled() bool { return false }

func containersNeedSetup() bool { return false }

// RunSetupInteractive is `takt machine setup-interactive`, which only Linux needs.
func RunSetupInteractive([]string) int {
	fmt.Fprintln(os.Stderr, "takt machine setup-interactive: only Linux needs it; here Interactive mode keeps its cores and memory free and jobs run in VMs")
	return 0
}
