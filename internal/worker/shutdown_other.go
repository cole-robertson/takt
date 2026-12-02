//go:build !windows

package worker

func windowsShuttingDown() bool { return false }
