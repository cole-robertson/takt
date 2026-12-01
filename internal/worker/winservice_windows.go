package worker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"takt.now/takt/internal/paths"
)

// The worker service on Windows (winservice.go): the supervisor the
// Scheduled Task runs, updates, removal, and what the worker needs from
// Windows while it serves.

// installWindowsService has nothing to do: the PowerShell installer
// registers the task after `takt worker join` (takt.exe writes no task).
func installWindowsService(string) error { return nil }

// finishUpdate leaves the downloaded takt.exe.new for the supervisor to
// put in place once this worker exits, and stages the coordinator's new
// windowless build beside its own (applyPendingUpdates). A coordinator
// without that build leaves the supervisor as it is.
func finishUpdate(exe string, download func(name, dst string) error) error {
	svc := filepath.Join(filepath.Dir(exe), winServiceExe)
	if _, err := os.Stat(svc); err == nil {
		if err := download(WindowsServiceBuild, svc+".new"); err != nil {
			fmt.Fprintf(os.Stderr, "takt worker: the supervisor stays as it is: %v\n", err)
		}
	}
	return nil
}

// uninstallWindowsService runs the uninstall.ps1 the installer put beside
// exe, once this worker has exited: it removes the Scheduled Task, the
// programs, the config and the PATH entry. Without it (a machine joined by
// hand), the config goes, and the supervisor stops with it.
func uninstallWindowsService(exe string) {
	_ = os.Remove(linkConfigPath())
	script := filepath.Join(filepath.Dir(exe), winUninstallScript)
	if _, err := os.Stat(script); err != nil {
		return
	}
	start := func(flags uint32) error {
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script)
		cmd.Dir = os.TempDir() // never the folder it deletes
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		return cmd.Start()
	}
	// It outlives this worker and the supervisor's Job Object.
	if start(createNewProcessGroup|createNoWindow|createBreakawayFromJob) != nil {
		_ = start(createNewProcessGroup | createNoWindow)
	}
}

// refreshPath sets this process's PATH to the one Windows gives a new
// program now (the system's, then the user's), so tools installed after
// the worker started (Git for Windows through winget) are found without a
// restart. Git for Windows' usual folders count even off the PATH.
func refreshPath() {
	read := func(root registry.Key, path string) string {
		k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
		if err != nil {
			return ""
		}
		defer k.Close()
		v, _, err := k.GetStringValue("Path")
		if err != nil {
			return ""
		}
		if x, err := registry.ExpandString(v); err == nil {
			v = x
		}
		return v
	}
	sys := read(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`)
	usr := read(registry.CURRENT_USER, "Environment")
	if sys == "" && usr == "" {
		return
	}
	parts := []string{sys, usr}
	if exe, err := os.Executable(); err == nil {
		parts = append(parts, filepath.Dir(exe))
	}
	path := strings.Join(parts, ";")
	os.Setenv("PATH", path)
	if _, err := exec.LookPath("git"); err != nil {
		for _, d := range []string{
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Git", "cmd"),
			filepath.Join(os.Getenv("ProgramFiles"), "Git", "cmd"),
		} {
			if _, err := os.Stat(filepath.Join(d, "git.exe")); err == nil {
				os.Setenv("PATH", path+";"+d)
				break
			}
		}
	}
}

// serveOS is what serving needs on Windows: the PATH kept current, and a
// program the installer set aside (a job ran it then) deleted.
func serveOS(exe string, done <-chan struct{}) {
	_ = os.Remove(exe + ".old")
	refreshPath()
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				refreshPath()
			}
		}
	}()
}

// runSupervise is `takt worker supervise`, what the worker's Scheduled Task
// runs (as takt-worker.exe): it starts `takt.exe worker serve` beside it
// with no window, its output in the worker's log, and starts it again
// whenever it exits, putting an update in place first, until the machine
// leaves Takt (its config is gone). One runs per user.
//
// `takt worker supervise coordinator`, the coordinator's task on a Windows
// coordinator, keeps `takt.exe serve` running the same way, for good.
func runSupervise(args []string) int {
	if len(args) == 1 && args[0] == "coordinator" {
		return superviseCoordinator()
	}
	name, _ := windows.UTF16PtrFromString(`Local\takt-worker-supervisor`)
	m, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return 0
	}
	if err == nil {
		defer windows.CloseHandle(m)
	}
	self, err := os.Executable()
	if err != nil {
		return 1
	}
	dir := filepath.Dir(self)
	exe := filepath.Join(dir, "takt.exe")
	logPath := windowsWorkerLog()
	_ = os.Remove(filepath.Join(dir, winServiceExe+".old"))
	// The worker leaves with the supervisor (the task ended, the person
	// logged off); the jobs it started leave this Job Object and run on.
	job, err := windows.CreateJobObject(nil, nil)
	if err == nil {
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
		_, _ = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		defer windows.CloseHandle(job)
	}
	backoff := 3 * time.Second
	for {
		if _, err := os.Stat(linkConfigPath()); err != nil {
			return 0 // removed from Takt
		}
		if err := applyPendingUpdates(dir); err != nil {
			appendLog(logPath, fmt.Sprintf("takt worker supervise: putting the update in place: %v\n", err))
		}
		started := time.Now()
		code := superviseOnce(exe, []string{"worker", "serve"}, logPath, job)
		if _, err := os.Stat(linkConfigPath()); err != nil {
			return 0
		}
		if time.Since(started) > time.Minute {
			backoff = 3 * time.Second
		} else if backoff < time.Minute {
			backoff *= 2
		}
		if _, err := os.Stat(exe + ".new"); err == nil {
			backoff = time.Second // an update to put in place
		}
		appendLog(logPath, fmt.Sprintf("takt worker supervise: the worker exited (%d); starting it again in %s\n", code, backoff))
		time.Sleep(backoff)
	}
}

// superviseCoordinator keeps `takt.exe serve` running, its output in
// coordinator.log. Its jobs are its worker's, so it needs no Job Object.
func superviseCoordinator() int {
	name, _ := windows.UTF16PtrFromString(`Local\takt-coordinator-supervisor`)
	m, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return 0
	}
	if err == nil {
		defer windows.CloseHandle(m)
	}
	self, err := os.Executable()
	if err != nil {
		return 1
	}
	exe := filepath.Join(filepath.Dir(self), "takt.exe")
	logPath := filepath.Join(filepath.Dir(windowsWorkerLog()), "coordinator.log")
	backoff := 3 * time.Second
	for {
		started := time.Now()
		code := superviseOnce(exe, []string{"serve"}, logPath, 0)
		if time.Since(started) > time.Minute {
			backoff = 3 * time.Second
		} else if backoff < time.Minute {
			backoff *= 2
		}
		appendLog(logPath, fmt.Sprintf("takt worker supervise: the coordinator exited (%d); starting it again in %s\n", code, backoff))
		time.Sleep(backoff)
	}
}

func superviseOnce(exe string, args []string, logPath string, job windows.Handle) int {
	rotateLog(logPath)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return -1
	}
	defer f.Close()
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(f, "takt worker supervise: %v\n", err)
		return -1
	}
	if job != 0 {
		if h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
			_ = windows.AssignProcessToJobObject(job, h)
			windows.CloseHandle(h)
		}
	}
	if err := resumeProcess(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
	}
	_ = cmd.Wait()
	return cmd.ProcessState.ExitCode()
}

// windowsWorkerLog is where the worker service writes what it does.
func windowsWorkerLog() string {
	dir := paths.StateDir()
	_ = os.MkdirAll(dir, 0o700)
	return filepath.Join(dir, "worker.log")
}

// rotateLog keeps the log under 10 MB, with the one before it beside it.
func rotateLog(path string) {
	if st, err := os.Stat(path); err == nil && st.Size() > 10<<20 {
		_ = os.Rename(path, path+".1")
	}
}

func appendLog(path, line string) {
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = io.WriteString(f, time.Now().Format("2006-01-02 15:04:05 ")+line)
		f.Close()
	}
}
