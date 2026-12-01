//go:build !windows

package worker

import "errors"

// A Windows worker's two steps to sleep (sleep_windows.go); elsewhere
// sleepCommand does it.

func startSuspend() error { return errors.New("only a Windows worker suspends this way") }

func suspendNow() int { return 1 }
