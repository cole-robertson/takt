package worker

import (
	"context"
	"fmt"
	"io"
	"os"

	"takt.now/takt/internal/model"
)

// Windows VMs run on Linux KVM hosts only (winvm.go).

// MaxWindowsVMs is how many Windows VMs one host runs at a time.
const MaxWindowsVMs = 2

func windowsVMReady() bool                { return false }
func windowsReadiness() []model.ReadyItem { return nil }
func keepWindowsImage(context.Context)    {}
func removeWindowsImage() []string        { return nil }
func kickWindowsImage()                   {}
func asksForWindows([]string) bool        { return false }
func windowsSetupBuilding() bool          { return false }

func runWindowsJob(context.Context, ExecRequest, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "Windows VMs run only on Linux KVM hosts"}
}

func runWindowsImageCLI([]string) int {
	fmt.Fprintln(os.Stderr, "Windows images are built on Linux KVM hosts")
	return 2
}

func runWindowsRunCLI([]string) int { return runWindowsImageCLI(nil) }
func runWindowsVMCLI([]string) int  { return runWindowsImageCLI(nil) }

// KeepWindowsImage gets a KVM host its Windows image (Linux only).
func KeepWindowsImage(context.Context) {}

// StartWindowsVM boots a Windows job's VM (Linux KVM hosts only).
func StartWindowsVM(context.Context, WinVMStart, io.Writer) (WinVMStarted, error) {
	return WinVMStarted{}, fmt.Errorf("Windows VMs run only on Linux KVM hosts")
}

// StopWindowsVM destroys a Windows job's VM (Linux KVM hosts only).
func StopWindowsVM(string, int) {}

// RetryWindowsImage starts a failed image build again (Linux only).
func RetryWindowsImage() error { return nil }
