package worker

import (
	"context"
	"io"
)

func macVMReady() bool { return false }

func macImagePulled(string) bool { return false }

func runInMacVM(context.Context, ExecRequest, string, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "macOS VMs run only on a Mac"}
}
