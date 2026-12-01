package worker

import (
	"context"
	"io"
)

func macVMReady() bool { return false }

func macImagePulled(string) bool { return false }

func keepMacImages(context.Context) {}

// The Linux VM's own runner (`takt worker vm-container`) runs inside it,
// never on Windows; a Windows machine hands its jobs over in
// runContainerInWSL instead of a Mac's runContainerInLinuxVM.
func runVMContainer() int { return 2 }
func runContainerInLinuxVM(context.Context, ExecRequest, string, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "a Tart Linux VM runs only on a Mac"}
}

func runInMacVM(context.Context, ExecRequest, string, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "macOS VMs run only on a Mac"}
}
