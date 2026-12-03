//go:build !linux

package worker

import "context"

// Only a Linux worker hears beforehand that its machine is about to sleep
// (sleepnotice_linux.go). A Windows worker reports its lid (lid_windows.go);
// otherwise the coordinator notices the link drop.

func sleepNotices(context.Context) <-chan bool { return nil }

func holdSleep() func() { return func() {} }
