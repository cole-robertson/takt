package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/gitship"
)

// Takt puts machines to sleep and wakes them with a magic packet. The worker
// only suspends; whether the machine can be woken again is the coordinator's
// check (power.Info), done before it asks.

// sleepCommand is how this OS suspends without a password: systemctl suspend
// through logind (with a polkit rule for a background service), pmset sleepnow
// on a Mac. A Windows worker would call SetSuspendState from powrprof.dll.
func sleepCommand() (string, error) {
	switch runtime.GOOS {
	case "linux":
		return "systemctl suspend", nil
	case "darwin":
		return "pmset sleepnow", nil
	}
	return "", fmt.Errorf("putting a %s machine to sleep isn't supported yet", runtime.GOOS)
}

// runSleep suspends this machine two seconds from now, so the coordinator
// hears back before the link drops.
func runSleep() int {
	cmd, err := sleepCommand()
	if err != nil {
		fmt.Fprintln(os.Stderr, "takt worker sleep:", err)
		return 1
	}
	if runtime.GOOS == "darwin" {
		pauseKeepAwake()
	}
	c := exec.Command("sh", "-c", "sleep 2; "+cmd)
	detachProcess(c)
	if err := c.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "takt worker sleep:", err)
		return 1
	}
	fmt.Println("going to sleep")
	return 0
}

func keepAwakeDir() string { return filepath.Join(gitship.WorkerCacheDir(), "keep-awake") }

// pauseKeepAwake drops the worker's idle-sleep assertion and keeps it from
// coming back for a few minutes, so an explicit sleep isn't held off.
func pauseKeepAwake() {
	dir := keepAwakeDir()
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "paused"), nil, 0o644)
	if data, err := os.ReadFile(filepath.Join(dir, "caffeinate.pid")); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
	}
}

const keepAwakePause = 3 * time.Minute

// watchForWake notices that the Mac slept (the wall clock jumped while the
// process was frozen) and makes the wake a full one. A wake by network
// packet is a "dark wake": macOS goes back to sleep within seconds whatever
// idle-sleep assertions are held, which dropped a job the coordinator had
// just woken the Mac for. Declaring user activity turns it into a full wake,
// and the keep-awake pause from Takt's own sleep no longer applies.
func watchForWake(ctx context.Context) {
	if runtime.GOOS != "darwin" {
		return
	}
	last := time.Now().Round(0)
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now().Round(0) // wall clock: it keeps running while the Mac sleeps
		if now.Sub(last) > 20*time.Second {
			_ = os.Remove(filepath.Join(keepAwakeDir(), "paused"))
			_ = exec.Command("caffeinate", "-u", "-t", "10").Start()
			fmt.Fprintf(os.Stderr, "takt worker: woke after %s asleep; staying awake\n", now.Sub(last).Round(time.Second))
		}
		last = now
	}
}

// keepAwake holds an idle-sleep assertion on a Mac for as long as the worker
// runs (caffeinate -i, tied to the worker's PID), so a Mac in service never
// dozes off between jobs; Amphetamine isn't needed. Takt's own sleep pauses it.
func keepAwake(ctx context.Context) {
	if runtime.GOOS != "darwin" {
		return
	}
	dir := keepAwakeDir()
	_ = os.MkdirAll(dir, 0o755)
	for ctx.Err() == nil {
		if info, err := os.Stat(filepath.Join(dir, "paused")); err == nil && time.Since(info.ModTime()) < keepAwakePause {
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
			continue
		}
		c := exec.CommandContext(ctx, "caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
		if err := c.Start(); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "caffeinate.pid"), []byte(strconv.Itoa(c.Process.Pid)), 0o644)
			_ = c.Wait()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
