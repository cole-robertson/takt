package worker

import (
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"takt.now/takt/internal/paths"
)

// A Windows job's command runs in a Job Object named after its attempt
// (jobObjectName), held open by the attempt's runner (run-detached). So
// stopping an attempt is terminating that Job Object, which ends every
// process the command started, and then its runner. The runner is found by
// the pid in its runtime directory, checked to still be a takt process.

// jobObjectName names an attempt's Job Object in the session's namespace,
// where the worker's own `takt worker stop` finds it.
func jobObjectName(jobID string, attempt int) string {
	return `Local\takt-job-` + AttemptKey(jobID, attempt)
}

// Stop terminates every attempt of a job and everything it started.
func Stop(jobID string) error {
	defer stopWSLJob(jobID) // a container job's containers, in the WSL distro
	for _, dir := range jobRuntimeDirs(sanitizeUnit(jobID), -1) {
		stopAttemptDir(dir)
	}
	return nil
}

// StopAttempt terminates one attempt of a job and everything it started.
func StopAttempt(jobID string, attempt int) error {
	defer stopWSLJob(jobID)
	for _, dir := range jobRuntimeDirs(sanitizeUnit(jobID), attempt) {
		stopAttemptDir(dir)
	}
	return nil
}

// stopAttemptDir ends the attempt whose runtime directory is dir: its Job
// Object first, then its runner if it doesn't finish within a few seconds
// (it writes the attempt's result once the command is gone).
func stopAttemptDir(dir string) {
	if name, err := windows.UTF16PtrFromString(`Local\takt-job-` + filepath.Base(dir)); err == nil {
		// CreateJobObject opens the attempt's Job Object when it exists; a
		// new, empty one is closed again at once.
		if h, err := windows.CreateJobObject(nil, name); err == nil {
			_ = windows.TerminateJobObject(h, 1)
			windows.CloseHandle(h)
		}
	}
	pid := readPIDFile(dir)
	for i := 0; i < 30 && takt(pid); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if takt(pid) {
		if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)); err == nil {
			_ = windows.TerminateProcess(h, 1)
			windows.CloseHandle(h)
		}
	}
}

// takt says whether pid is a running takt process (not a process that
// reused a finished runner's pid).
func takt(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if windows.GetExitCodeProcess(h, &code) != nil || code != 259 { // STILL_ACTIVE
		return false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return false
	}
	name := strings.ToLower(filepath.Base(windows.UTF16ToString(buf[:n])))
	return strings.HasPrefix(name, "takt")
}

// processStart is when pid started, or the zero time.
func processStart(pid int) time.Time {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return time.Time{}
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return time.Time{}
	}
	return time.Unix(0, created.Nanoseconds())
}

// Reap stops every attempt on this machine that this coordinator started
// (owner, see OwnsJob), whose runner still runs, that is not in keep, and
// that started more than grace ago: work the coordinator has forgotten.
// Jobs another coordinator started are never touched.
func Reap(keep map[string]bool, grace time.Duration, owner string) ReapResult {
	var res ReapResult
	now := time.Now()
	base := filepath.Join(paths.DefaultCacheDir(), "jobs")
	dirs, _ := os.ReadDir(base)
	for _, d := range dirs {
		key := d.Name()
		job, _, ok := splitAttemptKey(key)
		if !ok || !d.IsDir() || keep[key] || !coordinatorJobID.MatchString(job) {
			continue
		}
		dir := filepath.Join(base, key)
		pid := readPIDFile(dir)
		if !takt(pid) {
			continue
		}
		if started := processStart(pid); started.IsZero() || now.Sub(started) < grace {
			continue
		}
		if !OwnsJob(job, owner) {
			continue
		}
		stopAttemptDir(dir)
		res.Reaped = append(res.Reaped, key)
	}
	if ReapWindowsVMs != nil {
		// A job's VM is one attempt's, as on a Linux host.
		ReapWindowsVMs(func(job string, attempt int) bool {
			return !keep[AttemptKey(job, attempt)] && coordinatorJobID.MatchString(job) && OwnsJob(job, owner) &&
				!attemptStartedWithin(job, attempt, grace, now)
		})
	}
	return res
}

// resumeProcess resumes every thread of a process started suspended, once
// it is in its Job Object.
func resumeProcess(pid int) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	var te windows.ThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	resumed := false
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != uint32(pid) {
			continue
		}
		h, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID)
		if err != nil {
			continue
		}
		_, _ = windows.ResumeThread(h)
		windows.CloseHandle(h)
		resumed = true
	}
	if !resumed {
		return windows.ERROR_NOT_FOUND
	}
	return nil
}
