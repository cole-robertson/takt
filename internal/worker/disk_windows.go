package worker

import (
	"context"
	"io"
)

// A Windows machine runs Takt's jobs only in its own VMs, which keep
// nothing between jobs: there is nothing for the disk policy to tidy.

func keepDisksTidy(context.Context) {}

func runTidyDiskCLI() int { return 2 }

func tidyBeforeJob(io.Writer) {}
