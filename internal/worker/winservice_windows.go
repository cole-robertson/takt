package worker

import (
	"errors"
	"fmt"
	"hash/fnv"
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

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// The worker service on Windows (winservice.go): the supervisor the
// Scheduled Task runs, updates, removal, and what the worker needs from
// Windows while it serves.

// installWindowsService has nothing to do: the PowerShell installer
// registers the task after `takt worker join` (takt.exe writes no task).
func installWindowsService(string) error { return nil }

// errUpdateLater means the update waits: it is tried again a minute later.
var errUpdateLater = errors.New("an update waits until no job runs this build")

// installUpdate installs the coordinator's build want. Under a supervisor
// that starts the build `current` names, it adds versions\takt-<want>.exe
// beside the running build and points `current` at it: nothing is renamed
// over a program that runs, and a job's runner keeps its build. Under an
// older supervisor, which renames takt.exe.new over takt.exe before it
// starts the worker again and otherwise starts the old build at once (an
// update loop), it waits until nothing else runs takt.exe. Either way the
// new windowless supervisor is staged for the next logon, and the build is
// put in versions for it.
func installUpdate(exe, want string, download func(name, dst string) error) error {
	dir := installDir(exe)
	versioned := os.Getenv(winSupervisorEnv) == "versions"
	if !versioned && othersRun(exe) {
		return errUpdateLater
	}
	dst := versionedExe(dir, want)
	if haveFile(dst) && buildVersion(dst) != want {
		// Saved under want's name, but another build: moved aside (it may
		// be running), and fetched again.
		_ = os.Rename(dst, fmt.Sprintf("%s.wrong-%d", dst, time.Now().UnixNano()))
	}
	if !haveFile(dst) {
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		tmp := dst + ".download"
		if err := download(ownBuild(), tmp); err != nil {
			return err
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if got := buildVersion(dst); got != want {
			_ = os.Remove(dst)
			return fmt.Errorf("the build fetched as %s says it is %q", want, got)
		}
	}
	if svc := filepath.Join(dir, winServiceExe); haveFile(svc) {
		if err := download(WindowsServiceBuild, svc+".new"); err != nil {
			fmt.Fprintf(os.Stderr, "takt worker: the supervisor stays as it is: %v\n", err)
		}
	}
	if err := setCurrentVersion(dir, want); err != nil {
		return err
	}
	if versioned {
		// The command people run, takt.exe beside the builds, follows the
		// worker: an update that left it behind left the person's CLI on
		// the old build.
		if err := updateCLI(dir, dst); err != nil {
			fmt.Fprintf(os.Stderr, "takt worker: %s stays on its old build: %v\n", filepath.Join(dir, "takt.exe"), err)
		}
		return nil
	}
	return copyFile(dst, exe+".new") // the older supervisor renames it over takt.exe
}

// installDir is the install folder of the build exe: its own folder, or
// the one above versions.
func installDir(exe string) string {
	dir := filepath.Dir(exe)
	if strings.EqualFold(filepath.Base(dir), "versions") {
		return filepath.Dir(dir)
	}
	return dir
}

func copyFile(src, dst string) error {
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

// othersRun says whether a process other than this one runs the program
// exe (a job's runner, an attach still streaming).
func othersRun(exe string) bool {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return true // can't tell: don't risk the loop
	}
	defer windows.CloseHandle(snap)
	self := uint32(os.Getpid())
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		if pe.ProcessID == self || !strings.EqualFold(windows.UTF16ToString(pe.ExeFile[:]), filepath.Base(exe)) {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pe.ProcessID)
		if err != nil {
			continue
		}
		buf := make([]uint16, windows.MAX_LONG_PATH)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil && strings.EqualFold(windows.UTF16ToString(buf[:n]), exe) {
			windows.CloseHandle(h)
			return true
		}
		windows.CloseHandle(h)
	}
	return false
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
	os.Setenv("PATH", strings.Join(parts, ";"))
	gitship.FindGit()
}

// serveOS is what serving needs on Windows: the worker above its jobs'
// priority (they run below normal, or idle in Interactive mode), so a
// heavy build never starves its link to the coordinator; the PATH kept
// current; and builds nothing runs any more deleted.
func serveOS(exe string, done <-chan struct{}) {
	_ = windows.SetPriorityClass(windows.CurrentProcess(), windows.ABOVE_NORMAL_PRIORITY_CLASS)
	_ = os.Remove(exe + ".old")
	dir := installDir(exe)
	tidy := func() {
		refreshPath()
		for _, f := range unusedBuilds(dir, currentVersion(dir), model.BuildVersion) {
			_ = os.Remove(f) // fails while a job's runner still runs it
		}
		for _, f := range oldSupervisors(dir) {
			_ = os.Remove(f)
		}
		for _, f := range oldCLIs(dir) {
			_ = os.Remove(f) // fails while a command still runs it
		}
	}
	tidy()
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				tidy()
			}
		}
	}()
}

// oldSupervisors are supervisors an update moved aside.
func oldSupervisors(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, winServiceExe+".old*"))
	return files
}

// runSupervise is `takt worker supervise`, what the worker's Scheduled Task
// runs (as takt-worker.exe): it starts the current build's `worker serve`
// beside it with no window, its output in the worker's log, and starts it
// again whenever it exits, putting an update in place first, until the
// machine leaves Takt (its config is gone). One runs per user.
//
// `takt worker supervise coordinator`, the coordinator's task on a Windows
// coordinator, keeps `takt.exe serve` running the same way, for good.
func runSupervise(args []string) int { return supervise(args, nil) }

// supervise is runSupervise until stop closes (the service is stopped):
// then the program it runs ends with it.
func supervise(args []string, stop <-chan struct{}) int {
	if len(args) == 1 && args[0] == "coordinator" {
		return superviseCoordinator(stop)
	}
	self, err := os.Executable()
	if err != nil {
		return 1
	}
	dir := filepath.Dir(self)
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(dir)))
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf(`Local\takt-worker-supervisor-%08x`, h.Sum32()))
	m, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return 0
	}
	if err == nil {
		defer windows.CloseHandle(m)
	}
	_ = windows.SetPriorityClass(windows.CurrentProcess(), windows.ABOVE_NORMAL_PRIORITY_CLASS)
	logPath := windowsWorkerLog()
	for _, f := range oldSupervisors(dir) {
		_ = os.Remove(f)
	}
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
			appendLog(logPath, fmt.Sprintf("takt worker supervise: the new supervisor waits for the next logon: %v\n", err))
		}
		exe := supervisedExe(dir)
		started := time.Now()
		code := superviseOnce(exe, []string{"worker", "serve"}, logPath, job, stop)
		if stopped(stop) {
			return 0
		}
		if _, err := os.Stat(linkConfigPath()); err != nil {
			return 0
		}
		if time.Since(started) > time.Minute {
			backoff = 3 * time.Second
		} else if backoff < time.Minute {
			backoff *= 2
		}
		wait := backoff
		if supervisedExe(dir) != exe {
			wait = time.Second // an update: start the new build at once
		}
		appendLog(logPath, fmt.Sprintf("takt worker supervise: the worker exited (%d); starting it again in %s\n", code, wait))
		if sleepOrStop(wait, stop) {
			return 0
		}
	}
}

func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

// sleepOrStop waits d, and says whether stop closed meanwhile.
func sleepOrStop(d time.Duration, stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	case <-time.After(d):
		return false
	}
}

// superviseCoordinator keeps `takt.exe serve` running, its output in
// coordinator.log. Its jobs are its worker's, so it needs no Job Object.
func superviseCoordinator(stop <-chan struct{}) int {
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
		code := superviseOnce(exe, []string{"serve"}, logPath, 0, stop)
		if stopped(stop) {
			return 0
		}
		if time.Since(started) > time.Minute {
			backoff = 3 * time.Second
		} else if backoff < time.Minute {
			backoff *= 2
		}
		appendLog(logPath, fmt.Sprintf("takt worker supervise: the coordinator exited (%d); starting it again in %s\n", code, backoff))
		if sleepOrStop(backoff, stop) {
			return 0
		}
	}
}

func superviseOnce(exe string, args []string, logPath string, job windows.Handle, stop <-chan struct{}) int {
	rotateLog(logPath)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return -1
	}
	defer f.Close()
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), winSupervisorEnv+"=versions")
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | windows.CREATE_SUSPENDED | windows.ABOVE_NORMAL_PRIORITY_CLASS}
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
	waited := make(chan struct{})
	go func() {
		select {
		case <-stop: // the service stops: its program ends (jobs left its Job Object and run on)
			_ = cmd.Process.Kill()
		case <-waited:
		}
	}()
	_ = cmd.Wait()
	close(waited)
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
