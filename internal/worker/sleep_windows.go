//go:build windows

package worker

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"takt.now/takt/internal/model"
)

var procSetSuspendState = windows.NewLazySystemDLL("powrprof.dll").NewProc("SetSuspendState")

// startSuspend starts `takt worker sleep --now` on its own, out of the
// worker's Job Object where it may, and returns: SetSuspendState doesn't
// return until the machine wakes, and the coordinator must hear back first.
func startSuspend() int {
	exe, err := workerExecutable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "takt worker sleep:", err)
		return 1
	}
	start := func(flags uint32) error {
		cmd := exec.Command(exe, "worker", "sleep", "--now")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
	if err := start(createNewProcessGroup | createNoWindow | createBreakawayFromJob); err != nil {
		if err := start(createNewProcessGroup | createNoWindow); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker sleep:", err)
			return 1
		}
	}
	fmt.Println("going to sleep")
	return 0
}

// suspendNow puts the machine to sleep two seconds from now: S3 where it
// has it, else Modern Standby. It calls SetSuspendState itself, never
// `rundll32 powrprof.dll,SetSuspendState`, which passes its arguments wrong
// and hibernates whenever hibernation is on.
func suspendNow() int {
	time.Sleep(2 * time.Second)
	at := time.Now()
	saveSleepAttempt(model.SleepAttempt{At: at})
	fail := func(what string, err error) int {
		msg := what + ": " + err.Error()
		fmt.Fprintln(os.Stderr, "takt worker sleep:", msg)
		saveSleepAttempt(model.SleepAttempt{At: at, Err: msg})
		return 1
	}
	if err := enableShutdownPrivilege(); err != nil {
		return fail("the shutdown privilege", err)
	}
	// SetSuspendState(bHibernate=FALSE, bForce=FALSE, bWakeupEventsDisabled=FALSE)
	if r, _, err := procSetSuspendState.Call(0, 0, 0); r == 0 {
		return fail("SetSuspendState", err)
	}
	// It returns once the machine wakes: right away means it never slept.
	back := time.Since(at).Round(time.Second)
	saveSleepAttempt(model.SleepAttempt{At: at, BackAfterSec: max(back.Seconds(), 1)})
	fmt.Fprintf(os.Stderr, "takt worker sleep: back after %s\n", back)
	return 0
}

// enableShutdownPrivilege turns on SeShutdownPrivilege, which every local
// user holds (disabled) and SetSuspendState needs.
func enableShutdownPrivilege() error {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok); err != nil {
		return err
	}
	defer tok.Close()
	var luid windows.LUID
	name, _ := windows.UTF16PtrFromString("SeShutdownPrivilege")
	if err := windows.LookupPrivilegeValue(nil, name, &luid); err != nil {
		return err
	}
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
	if err := windows.AdjustTokenPrivileges(tok, false, &tp, uint32(unsafe.Sizeof(tp)), nil, nil); err != nil {
		return err
	}
	return nil
}
