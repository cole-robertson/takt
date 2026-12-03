//go:build !linux && !windows

package worker

import "io"

// hereDocker is a --here job's own Docker endpoint, Linux's only
// (heredocker_linux.go): elsewhere a --here job's containers run in the
// machine's Docker VM, outside the job's cap.
type hereDocker struct{}

func startHereDocker(ExecRequest, string, io.Writer) *hereDocker { return nil }

func (d *hereDocker) env() string         { return "" }
func (d *hereDocker) cgroupDir() string   { return "" }
func (d *hereDocker) stopContainers() int { return 0 }
func (d *hereDocker) close()              {}
func (d *hereDocker) counted() bool       { return false }
