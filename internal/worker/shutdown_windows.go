package worker

import "golang.org/x/sys/windows"

var procGetSystemMetrics = windows.NewLazySystemDLL("user32.dll").NewProc("GetSystemMetrics")

// smShuttingDown is GetSystemMetrics' SM_SHUTTINGDOWN: nonzero while the
// current session is shutting down.
const smShuttingDown = 0x2000

// windowsShuttingDown says whether Windows is shutting down or restarting.
// Windows ends the worker with a console shutdown event (a SIGTERM to Go)
// before its service hears of the shutdown, so the worker asks itself.
func windowsShuttingDown() bool {
	if procGetSystemMetrics.Find() != nil {
		return false
	}
	r, _, _ := procGetSystemMetrics.Call(smShuttingDown)
	return r != 0
}
