//go:build !windows

package worker

// A Windows worker's two steps to sleep (sleep_windows.go); elsewhere
// sleepCommand does it.

func startSuspend() int { return 1 }

func suspendNow() int { return 1 }
