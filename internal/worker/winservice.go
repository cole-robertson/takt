package worker

import (
	"errors"
	"os"
	"path/filepath"
)

// A Windows machine's worker service is a per-user Scheduled Task, so
// joining needs no administrator. The PowerShell installer the coordinator
// serves (install.ps1) registers it with Register-ScheduledTask and writes
// uninstall.ps1, which removes it: takt.exe itself never writes a program
// or a scheduled task, which is what malware does to stay on a machine and
// what Windows Defender's behavior detection stops (it quarantined a build
// that did). The task runs takt-worker.exe, the coordinator's windowless
// build of takt (a console program started at logon opens a window, in
// Windows Terminal on Windows 11), which only supervises: it runs
// `takt.exe worker serve` with no window, starts it again whenever it
// exits, and puts updates in place while it isn't running.

// winServiceExe is the windowless build the task runs, as installed.
const winServiceExe = "takt-worker.exe"

// WindowsServiceBuild is that build as the coordinator serves it (GET
// /bin/<name>), built by script/deploy-local with -H windowsgui.
const WindowsServiceBuild = "takt-worker-windows-amd64.exe"

// winUninstallScript is what the installer writes beside takt.exe, and the
// worker runs when the machine is removed from Takt.
const winUninstallScript = "uninstall.ps1"

// applyPendingUpdates puts the builds an update downloaded beside the
// programs in dir (<name>.new) in their place: takt.exe, which doesn't run
// then, at once; the running supervisor by moving it aside to .old first,
// so the new one runs from the next logon.
func applyPendingUpdates(dir string) error {
	var errs []error
	exe := filepath.Join(dir, "takt.exe")
	if _, err := os.Stat(exe + ".new"); err == nil {
		errs = append(errs, os.Rename(exe+".new", exe))
	}
	svc := filepath.Join(dir, winServiceExe)
	if _, err := os.Stat(svc + ".new"); err == nil {
		_ = os.Remove(svc + ".old")
		if err := os.Rename(svc, svc+".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else {
			errs = append(errs, os.Rename(svc+".new", svc))
		}
	}
	return errors.Join(errs...)
}
