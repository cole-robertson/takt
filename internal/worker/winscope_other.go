//go:build !linux && !windows

package worker

func adoptVMScope(string, int, bool) error { return nil }
