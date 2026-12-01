package worker

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"takt.now/takt/internal/power"
)

// A cloud VM or a server in a closet has nobody at it: the advice for a
// machine someone uses (the one-time setup that lets container jobs yield
// in Interactive mode) only clutters its join, takt machines and its
// dashboard card. A machine counts as having nobody at it when it is a
// virtual machine, or when no display is connected and nobody is logged in
// at its own seat (a login over SSH has no seat).

// nobodyAtIt says whether nobody sits at this machine. Linux only: a Mac or
// a Windows machine is someone's desktop.
var nobodyAtIt = func() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if virtualMachine() != "" {
		return true
	}
	return !displayConnected("/sys/class/drm") && !seatedSession("/run/systemd/sessions")
}

var virt struct {
	once sync.Once
	name string
}

// virtualMachine names this machine's hypervisor when it is a virtual
// machine (it doesn't become one while the worker runs).
func virtualMachine() string {
	virt.once.Do(func() { virt.name = power.Virtual() })
	return virt.name
}

// displayConnected says whether any display connector under drm (a
// /sys/class/drm) has a monitor plugged in.
func displayConnected(drm string) bool {
	paths, _ := filepath.Glob(filepath.Join(drm, "*", "status"))
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == "connected" {
			return true
		}
	}
	return false
}

// seatedSession says whether someone is logged in at a seat of this machine
// (its own keyboard and screen, a greeter included): logind's session files
// under dir name the seat; an SSH session names none.
func seatedSession(dir string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "SEAT="); ok && strings.TrimSpace(v) != "" {
				return true
			}
		}
	}
	return false
}

var console struct {
	sync.Mutex
	nobody bool
	at     time.Time
}

// nobodyAtItNow is nobodyAtIt, read again at most once a minute: a monitor
// gets plugged in, someone logs in at it.
func nobodyAtItNow() bool {
	console.Lock()
	defer console.Unlock()
	if console.at.IsZero() || time.Since(console.at) > StaticProbeTTL {
		console.nobody, console.at = nobodyAtIt(), time.Now()
	}
	return console.nobody
}
