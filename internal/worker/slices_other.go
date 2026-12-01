//go:build !linux && !windows

package worker

// prepareJobSlices: only Linux runs jobs in systemd slices.
func prepareJobSlices(bool) {}

func ensureJobSlices() {}
