//go:build !linux && !windows

package worker

func adoptVMScope(string, int) error { return nil }
