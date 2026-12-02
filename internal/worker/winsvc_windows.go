//go:build windows

package worker

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows/svc"
)

// runService is `takt-worker.exe worker service [coordinator]`: what the
// Windows services of a system install run (paths.System). The service
// control manager starts it at boot, with no one logged on, as Takt's own
// account; it runs the same supervisor as the per-user Scheduled Task
// (supervise), and ends what it runs when the service stops. When the
// supervisor ends on its own (the machine was removed from Takt) the
// service stops cleanly, so its recovery actions don't start it again.
func runService(args []string) int {
	name := WindowsWorkerService
	if len(args) == 1 && args[0] == "coordinator" {
		name = WindowsCoordinatorService
	}
	isSvc, err := svc.IsWindowsService()
	if err != nil || !isSvc {
		fmt.Fprintf(os.Stderr, "takt worker service is what the Windows service %s runs; start it with Start-Service %s\n", name, name)
		return 2
	}
	if err := svc.Run(name, &serviceHandler{args: args}); err != nil {
		appendLog(windowsWorkerLog(), fmt.Sprintf("takt worker service: %v\n", err))
		return 1
	}
	return 0
}

type serviceHandler struct{ args []string }

// worker says whether the service runs the worker, not the coordinator.
func (h *serviceHandler) worker() bool {
	return !(len(h.args) == 1 && h.args[0] == "coordinator")
}

func (h *serviceHandler) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	stop := make(chan struct{})
	done := make(chan int, 1)
	go func() { done <- supervise(h.args, stop) }()
	accepts := svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.Running, Accepts: accepts}
	for {
		select {
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 20000}
				if c.Cmd == svc.Shutdown && h.worker() {
					// Windows itself is shutting down (or restarting), not just
					// this service: say so while the network is still up, so
					// the coordinator shows the machine off, not asleep. The
					// worker it supervises is ended, never asked to stop, so
					// it can't say it itself.
					if cfg, err := loadLinkConfig(); err == nil {
						sayGoodbye(cfg)
					}
				}
				close(stop)
				select {
				case <-done:
				case <-time.After(15 * time.Second):
				}
				return false, 0
			}
		case code := <-done:
			// Removed from Takt, or never joined: stop, and stay stopped.
			appendLog(windowsWorkerLog(), fmt.Sprintf("takt worker service: the supervisor ended (%d): this machine isn't joined; the service stays stopped until it joins again\n", code))
			return false, 0
		}
	}
}
