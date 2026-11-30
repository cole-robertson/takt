package worker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"takt.now/takt/internal/paths"
)

// The worker service on Windows (winservice.go): installing and removing
// its Scheduled Task, the supervisor the task runs, and what the worker
// needs from Windows while it serves.

// installWindowsService puts the windowed copy beside exe, registers the
// Scheduled Task and starts it.
func installWindowsService(exe string) error {
	dir := filepath.Dir(exe)
	svc := filepath.Join(dir, winServiceExe)
	if err := writeWindowedCopy(exe, svc); err != nil {
		return err
	}
	u, err := user.Current()
	if err != nil {
		return fmt.Errorf("who is joining: %w", err)
	}
	// A worker already running (joining again) stops first; the jobs it
	// started run on and are found again.
	_ = schtasks("/End", "/TN", winTaskName)
	xmlPath := filepath.Join(os.TempDir(), fmt.Sprintf("takt-worker-%d.xml", os.Getpid()))
	if err := os.WriteFile(xmlPath, utf16File(winTaskXML(svc, dir, u.Username)), 0o600); err != nil {
		return err
	}
	defer os.Remove(xmlPath)
	if err := schtasks("/Create", "/TN", winTaskName, "/XML", xmlPath, "/F"); err != nil {
		return err
	}
	if err := schtasks("/Run", "/TN", winTaskName); err != nil {
		fmt.Fprintf(os.Stderr, "takt: the worker starts at the next logon (%v)\n", err)
	}
	return nil
}

func schtasks(args ...string) error {
	cmd := exec.Command("schtasks.exe", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("schtasks %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

// writeWindowedCopy writes exe's windowed copy to dst, setting a running
// one aside first (Windows can't overwrite a program that runs).
func writeWindowedCopy(exe, dst string) error {
	raw, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	gui, err := windowedCopy(raw)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst+".new", gui, 0o755); err != nil {
		return err
	}
	return replaceExe(dst+".new", dst)
}

// replaceExe moves newPath over exe, which may be running: Windows lets a
// running program be renamed, not replaced, so it goes aside to exe.old
// (deleted the next time, once nothing runs it).
func replaceExe(newPath, exe string) error {
	_ = os.Remove(exe + ".old")
	if err := os.Rename(newPath, exe); err == nil {
		return nil
	}
	if err := os.Rename(exe, exe+".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(newPath)
		return err
	}
	return os.Rename(newPath, exe)
}

// uninstallWindowsService removes the Scheduled Task, the worker's config
// and its programs, and its folder from the user's PATH. The supervisor
// sees the config gone and stops once this worker exits; the programs,
// which still run until then, are deleted a few seconds later.
func uninstallWindowsService(exe string) {
	_ = schtasks("/Delete", "/TN", winTaskName, "/F")
	_ = os.Remove(linkConfigPath())
	dir := filepath.Dir(exe)
	removeFromUserPath(dir)
	var files []string
	for _, f := range []string{exe, exe + ".old", filepath.Join(dir, winServiceExe), filepath.Join(dir, winServiceExe+".old")} {
		files = append(files, `"`+f+`"`)
	}
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       `cmd.exe /d /c "ping -n 6 127.0.0.1 >nul & del /f /q ` + strings.Join(files, " ") + ` & rmdir "` + dir + `""`,
		CreationFlags: createNewProcessGroup | createNoWindow | createBreakawayFromJob,
	}
	if cmd.Start() != nil {
		cmd.SysProcAttr.CreationFlags &^= createBreakawayFromJob
		_ = cmd.Start()
	}
}

// removeFromUserPath takes dir out of the user's PATH (the installer put
// it there).
func removeFromUserPath(dir string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	cur, typ, err := k.GetStringValue("Path")
	if err != nil {
		return
	}
	var keep []string
	for _, p := range strings.Split(cur, ";") {
		if p != "" && !strings.EqualFold(strings.TrimRight(p, `\`), strings.TrimRight(dir, `\`)) {
			keep = append(keep, p)
		}
	}
	if next := strings.Join(keep, ";"); next != cur {
		if typ == registry.EXPAND_SZ {
			_ = k.SetExpandStringValue("Path", next)
		} else {
			_ = k.SetStringValue("Path", next)
		}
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

// serveOS is what serving needs on Windows: the PATH kept current, and
// the program an update set aside deleted once it no longer runs.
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

// afterSelfUpdate puts the new build's windowed copy in place for the
// next logon (the running supervisor keeps the old one until then).
func afterSelfUpdate(exe string) {
	_ = writeWindowedCopy(exe, filepath.Join(filepath.Dir(exe), winServiceExe))
}

// runSupervise is `takt worker supervise`, what the Scheduled Task runs:
// it starts `takt.exe worker serve` beside it with no window, its output
// in the worker's log, and starts it again whenever it exits, until the
// machine leaves Takt (its config is gone). One runs per user.
func runSupervise() int {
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
	exe := filepath.Join(filepath.Dir(self), "takt.exe")
	logPath := windowsWorkerLog()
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
		started := time.Now()
		code := superviseOnce(exe, logPath, job)
		if _, err := os.Stat(linkConfigPath()); err != nil {
			return 0
		}
		if time.Since(started) > time.Minute {
			backoff = 3 * time.Second
		} else if backoff < time.Minute {
			backoff *= 2
		}
		appendLog(logPath, fmt.Sprintf("takt worker supervise: the worker exited (%d); starting it again in %s\n", code, backoff))
		time.Sleep(backoff)
	}
}

func superviseOnce(exe, logPath string, job windows.Handle) int {
	rotateLog(logPath)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return -1
	}
	defer f.Close()
	cmd := exec.Command(exe, "worker", "serve")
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
