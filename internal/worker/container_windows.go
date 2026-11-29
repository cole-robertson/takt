//go:build windows

package worker

import (
	"context"
	"io"

	"takt.now/takt/internal/model"
)

// Windows workers run jobs on the host only.

func ProbeDocker() *model.DockerEngine { return nil }

func runInContainer(_ context.Context, _ ExecRequest, _ string, _ io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "containers are not supported on windows workers"}
}

func StopContainers(string)              {}
func PauseContainers(string, bool)       {}
func ListJobContainers() map[string]bool { return nil }
