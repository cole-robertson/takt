//go:build !linux

package worker

// prepareJobSlices: only Linux runs jobs in systemd slices.
func prepareJobSlices(bool) {}

func ensureJobSlices() {}
