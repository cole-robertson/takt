package worker

import (
	"context"
	"io"

	"takt.now/takt/internal/model"
)

func macVMReady() bool { return false }

func macImagePulled(string) bool { return false }

func readiness(model.Machine) []model.ReadyItem { return nil }

func keepMacImages(context.Context) {}

func linuxVMAvailable() bool             { return false }
func linuxVMDocker() *model.DockerEngine { return nil }
func stopIdleLinuxVM()                   {}
func runVMContainer() int                { return 2 }
func runContainerInLinuxVM(context.Context, ExecRequest, string, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "Linux VMs run only on a Mac"}
}

func runInMacVM(context.Context, ExecRequest, string, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "macOS VMs run only on a Mac"}
}
