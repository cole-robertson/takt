package worker

import (
	"context"
	"io"
)

// A Windows machine runs Takt's jobs only in its own VMs, which keep
// nothing between jobs: there is nothing for the disk policy to tidy.

func keepDisksTidy(context.Context) {}

// KeepDisksTidy is keepDisksTidy for the coordinator's own machine.
func KeepDisksTidy(context.Context) {}

func runTidyDiskCLI() int { return 2 }

func tidyBeforeJob(io.Writer) {}
