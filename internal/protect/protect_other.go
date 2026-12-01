//go:build !linux

package protect

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

// HasSystemdUser is false: there is no systemd here.
func HasSystemdUser() bool { return false }

// EnsureSlices reports how sessions are protected where there are no
// systemd slices: jobs run in VMs with memory of their own.
func EnsureSlices() (Result, error) {
	msg := "macOS has no systemd slices: jobs run in VMs with memory of their own, and admission keeps memory free"
	if runtime.GOOS == "windows" {
		msg = "Windows has no systemd slices: admission keeps memory free"
	}
	return Result{
		OS:        runtime.GOOS,
		Protected: true,
		Message:   msg,
	}, nil
}

// ProtectSelf is a documented no-op on macOS/Windows where admission headroom + watchdogs protect sessions.
func ProtectSelf(callerPID int) (Result, error) {
	res, err := EnsureSlices()
	res.AlreadyProtected = true
	return res, err
}

// RunAgent runs cmdArgs directly on macOS/Windows (forwarding stdio and exit status).
func RunAgent(name, memHigh, memMax string, cmdArgs []string) error {
	if len(cmdArgs) == 0 {
		return fmt.Errorf("missing command")
	}
	binPath, err := exec.LookPath(cmdArgs[0])
	if err != nil {
		return fmt.Errorf("%s: command not found", cmdArgs[0])
	}
	c := exec.Command(binPath, cmdArgs[1:]...)
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}
