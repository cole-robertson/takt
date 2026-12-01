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
// on a Mac. A Windows worker calls SetSuspendState itself (sleep_windows.go).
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
// hears back before the link drops. now is the Windows worker's own second
// step, which suspends.
func runSleep(now bool) int {
	if runtime.GOOS == "windows" {
		if now {
			return suspendNow()
		}
		return startSuspend()
	}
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

// stayAwake turns the wake Takt asked for into a full one: a wake by network
// packet is a "dark wake", which macOS ends within seconds whatever idle-sleep
// assertions are held (a job the coordinator had woken the Mac for was lost).
// Declaring user activity makes it a full wake; the keep-awake then holds it.
// wokeRecently says whether the worker saw the Mac wake from sleep in the
// last ten minutes.
func wokeRecently() bool {
	info, err := os.Stat(filepath.Join(keepAwakeDir(), "woke"))
	return err == nil && time.Since(info.ModTime()) < 10*time.Minute
}

func stayAwake() int {
	if runtime.GOOS != "darwin" {
		return 0
	}
	_ = os.Remove(filepath.Join(keepAwakeDir(), "paused"))
	// Declaring user activity turns the display on, and a shared monitor
	// switches its input to the Mac. Do it only when the Mac has just woken,
	// which is the only time a dark wake can end in sleep mid-job.
	if !wokeRecently() {
		return 0
	}
	c := exec.Command("caffeinate", "-u", "-t", "10")
	if err := c.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "takt worker stay-awake:", err)
		return 1
	}
	go c.Wait() // reap it when its 10 seconds are up
	return 0
}

// watchForWake notices that the Mac slept (the wall clock jumped while the
// process was frozen) and lifts the keep-awake pause from Takt's own sleep.
// It doesn't keep the Mac awake: macOS also wakes by itself for maintenance
// and should go back to sleep. When Takt woke the Mac for work, the
// coordinator runs `takt worker stay-awake` once it reconnects.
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
			_ = os.MkdirAll(keepAwakeDir(), 0o755)
			_ = os.WriteFile(filepath.Join(keepAwakeDir(), "woke"), nil, 0o644)
			fmt.Fprintf(os.Stderr, "takt worker: woke after %s asleep\n", now.Sub(last).Round(time.Second))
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
