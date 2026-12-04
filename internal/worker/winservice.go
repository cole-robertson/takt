package worker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// A Windows machine's worker service is a per-user Scheduled Task, so
// joining needs no administrator. The PowerShell installer the coordinator
// serves (install.ps1) registers it with Register-ScheduledTask and writes
// uninstall.ps1, which removes it: takt.exe itself never writes a scheduled
// task, which is what malware does to stay on a machine and what Windows
// Defender's behavior detection stops (it quarantined a build that did).
// The task runs takt-worker.exe, the coordinator's windowless build of takt
// (a console program started at logon opens a window, in Windows Terminal
// on Windows 11), which only supervises: it runs the current build's
// `worker serve` with no window and starts it again whenever it exits.
//
// Builds are versioned so nothing is ever renamed over a program that
// runs (Windows refuses, and a job's runner keeps its build open for as
// long as the job runs): each build lives in versions\takt-<version>.exe,
// the file `current` names the one the supervisor starts, an update adds a
// build and points `current` at it, and a job's runner keeps the build it
// started with. Builds nothing runs any more are deleted.

// The services of a system install (paths.System) on Windows: the
// installer (the PowerShell the coordinator serves, or the one takt system
// script prints) registers them to run takt-worker.exe worker service
// [coordinator] as the account takt; takt.exe registers none itself.
const (
	WindowsWorkerService      = "takt-worker"
	WindowsCoordinatorService = "takt-coordinator"
)

// HereRefusedOnWindowsSystem is why a --here job doesn't run on a Windows
// system install: the worker is a service of Takt's account, which can't
// act as the person in their checkout. Its way out is the exact line, for
// the PowerShell the person is in: the installer run again over a
// whole-machine install updates it, so takt uninstall comes first.
const HereRefusedOnWindowsSystem = "--here jobs don't run in your folders on this Windows machine: Takt runs here as a service of its own account, which can't act as you. Run the job without --here, in a git project (Takt ships your changes to it). To use --here, install Takt for you alone instead: takt uninstall, then in PowerShell: $env:TAKT_USER=1; irm " + WindowsInstallURL + " | iex"

// WindowsInstallURL is Takt's installer for Windows.
const WindowsInstallURL = "https://takt.now/install.ps1"

// HereRefused says why a --here job in dir can't run on this machine: on
// Windows, where Takt runs for the whole machine, its worker is a service
// of Takt's own account, which can't act as the person whose folder it is
// (Windows has no sudo, and Takt keeps no one's password), and must not
// get into their files. Takt's own folders are fine. "" elsewhere.
func HereRefused(dir string) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	sys, ok := paths.SystemInstall()
	if !ok {
		return ""
	}
	for _, own := range []string{sys.Home, sys.Cache, sys.State} {
		if own != "" && dir != "" && strings.HasPrefix(strings.ToLower(filepath.Clean(dir)), strings.ToLower(filepath.Clean(own))+string(filepath.Separator)) {
			return ""
		}
	}
	return HereRefusedOnWindowsSystem
}

// WindowsServiceHere is, on a Windows machine where Takt runs for the
// whole machine, where a job sent from a folder that is no project (a
// first try, takt run -- echo hello from the home folder) runs: a folder
// of Takt's own, as its account. ok is false elsewhere.
func WindowsServiceHere() (dir string, ok bool) {
	if runtime.GOOS != "windows" {
		return "", false
	}
	sys, ok := paths.SystemInstall()
	if !ok || sys.Cache == "" {
		return "", false
	}
	return filepath.Join(sys.Cache, "here"), true
}

// winServiceExe is the windowless build the task runs, as installed.
const winServiceExe = "takt-worker.exe"

// WindowsServiceBuild is that build as the coordinator serves it (GET
// /bin/<name>), built by script/deploy-local with -H windowsgui.
const WindowsServiceBuild = "takt-worker-windows-amd64.exe"

// winUninstallScript is what the installer writes beside takt.exe, and the
// worker runs when the machine is removed from Takt.
const winUninstallScript = "uninstall.ps1"

// winSupervisorEnv tells `worker serve` its supervisor starts the build
// `current` names, so an update needs no rename; a worker started by an
// older supervisor (which ran takt.exe itself) doesn't see it.
const winSupervisorEnv = "TAKT_SUPERVISOR"

// versionedExe is where the build of version lives under the install
// folder dir.
func versionedExe(dir, version string) string {
	return filepath.Join(dir, "versions", "takt-"+version+".exe")
}

// currentVersion is the version `current` in dir names, or "".
func currentVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "current"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// setCurrentVersion points `current` in dir at version.
func setCurrentVersion(dir, version string) error {
	tmp := filepath.Join(dir, "current.tmp")
	if err := os.WriteFile(tmp, []byte(version+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "current"))
}

// supervisedExe is the build the supervisor starts: the one `current`
// names when it is there, else takt.exe (an install from before versions).
func supervisedExe(dir string) string {
	if v := currentVersion(dir); v != "" {
		if p := versionedExe(dir, v); haveFile(p) {
			return p
		}
	}
	return filepath.Join(dir, "takt.exe")
}

// unusedBuilds are the builds in dir's versions folder other than keep's,
// and downloads an update left unfinished: deleting them fails for a build
// a job still runs, which is deleted on a later try.
func unusedBuilds(dir string, keep ...string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "versions", "takt-*"))
	var out []string
	for _, f := range files {
		kept := false
		for _, k := range keep {
			if k != "" && strings.EqualFold(f, versionedExe(dir, k)) {
				kept = true
			}
		}
		if !kept {
			out = append(out, f)
		}
	}
	return out
}

// applyPendingUpdates puts a new supervisor an update downloaded
// (takt-worker.exe.new) in place, moving the running one aside (.old-*),
// so the new one runs from the next logon; and, for an install from before
// versions, a takt.exe.new over takt.exe when nothing runs it. A failure
// leaves everything as it is.
func applyPendingUpdates(dir string) error {
	var errs []error
	exe := filepath.Join(dir, "takt.exe")
	if haveFile(exe + ".new") {
		errs = append(errs, os.Rename(exe+".new", exe))
	}
	svc := filepath.Join(dir, winServiceExe)
	if haveFile(svc + ".new") {
		// Aside under a name of its own: one moved aside before may still be
		// open, and Windows refused to replace it.
		aside := fmt.Sprintf("%s.old-%d", svc, time.Now().UnixNano())
		if err := os.Rename(svc, aside); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else {
			errs = append(errs, os.Rename(svc+".new", svc))
		}
	}
	return errors.Join(errs...)
}

func haveFile(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// pathHas says whether the PATH value list names dir.
func pathHas(list, dir string) bool {
	for _, p := range strings.Split(list, ";") {
		if strings.EqualFold(strings.TrimRight(p, `\/`), strings.TrimRight(dir, `\/`)) {
			return true
		}
	}
	return false
}

// updateCLI puts build in dir's takt.exe, when that is Takt's own copy:
// a new file renamed over it, or, when a running takt.exe holds it,
// renamed aside first (Windows lets a running program be renamed, not
// replaced). What was set aside goes once nothing runs it (serveOS).
func updateCLI(dir, build string) error {
	cli := filepath.Join(dir, "takt.exe")
	if !haveFile(cli) {
		return nil // no takt.exe of Takt's here
	}
	tmp := cli + ".new"
	if err := copyProgram(build, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, cli); err == nil {
		return nil
	}
	aside := fmt.Sprintf("%s.old-%d", cli, time.Now().UnixNano())
	if err := os.Rename(cli, aside); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, cli); err != nil {
		_ = os.Rename(aside, cli)
		return err
	}
	return nil
}

// oldCLIs are takt.exe builds an update moved aside.
func oldCLIs(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "takt.exe.old-*"))
	return files
}

// copyProgram copies the program src to dst.
func copyProgram(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
