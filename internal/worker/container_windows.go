//go:build windows

package worker

import (
	"context"
	"io"

	"takt.now/takt/internal/model"
)

// Windows workers will run Linux containers through Docker Desktop; until
// then they run no jobs.

func ProbeDocker() *model.DockerEngine { return nil }

func runInContainer(_ context.Context, _ ExecRequest, _ string, _ io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "containers are not supported on windows workers"}
}

func StopContainers(string, int)         {}
func ListJobContainers() map[string]bool { return nil }

// runPushImage: Windows workers build no images yet.
func runPushImage(string) int { return 2 }
