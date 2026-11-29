//go:build !linux

package protect

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

// EnsureSlices reports the native protection active on macOS or Windows.
func EnsureSlices(memoryLow string) (Result, error) {
	msg := "macOS: Takt reserves active coding-agent RSS + 1.5 GB desktop headroom during admission and enforces job --mem caps with a live RSS watchdog (macOS has no systemd cgroup slices)"
	if runtime.GOOS == "windows" {
		msg = "Windows: Takt enforces job --mem caps via Windows Job Objects and reserves headroom during admission (Windows has no systemd cgroup slices)"
	}
	return Result{
		OS:        runtime.GOOS,
		Protected: true,
		Message:   msg,
	}, nil
}

// ProtectSelf is a documented no-op on macOS/Windows where admission headroom + watchdogs protect sessions.
func ProtectSelf(callerPID int, memoryLow string) (Result, error) {
	res, err := EnsureSlices(memoryLow)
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
