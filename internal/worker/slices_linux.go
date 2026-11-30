package worker

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"

	"takt.now/takt/internal/protect"
)

// Jobs on Linux run in scopes in takt-jobs.slice, whose weights are what
// put them behind the person's desktop and the agent sessions. On a bare
// machine nothing else creates that slice: systemd would make it on demand
// with default weights, level with the desktop. So the worker writes
// Takt's own slice units (takt.slice, takt-agents.slice, takt-jobs.slice)
// before its first job, on every machine, coordinator or joined. Without a
// systemd user manager there are no slices, and admission's headroom is
// what protects the machine.
var slicesOnce sync.Once

func ensureJobSlices() {
	slicesOnce.Do(func() {
		if !hasSystemdUser() || testing.Testing() { // tests never rewrite the host's slices
			return
		}
		if _, err := protect.EnsureSlices(""); err != nil {
			fmt.Fprintf(os.Stderr, "takt: Takt's systemd slices: %v\n", err)
		}
	})
}

// takt-jobs.slice's weights as protect.EnsureSlices writes them, and in
// Desktop mode, when jobs yield to the agent sessions beside them and,
// through takt.slice, to the person's own programs.
const (
	jobsSliceWeight        = "50"
	jobsSliceDesktopWeight = "1"
)

var (
	desktopSliceMu  sync.Mutex
	desktopSliceSet *bool
)

// setDesktopSlice gives takt-jobs.slice the lowest CPU and IO weights while
// the machine is in Desktop mode, and Takt's usual ones otherwise. A scope's
// own weight counts only against the other jobs; what the desktop competes
// with is the slice. It is a runtime property, best effort: a cgroup
// controller systemd doesn't delegate is skipped.
func setDesktopSlice(desktop bool) {
	if !hasSystemdUser() || testing.Testing() {
		return
	}
	desktopSliceMu.Lock()
	defer desktopSliceMu.Unlock()
	if desktopSliceSet != nil && *desktopSliceSet == desktop {
		return
	}
	w := jobsSliceWeight
	if desktop {
		w = jobsSliceDesktopWeight
	}
	if out, err := exec.Command("systemctl", desktopSliceArgs(w)...).CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "takt: takt-jobs.slice weights: %v: %s\n", err, out)
		return
	}
	desktopSliceSet = &desktop
}

func desktopSliceArgs(weight string) []string {
	return []string{"--user", "set-property", "--runtime", "takt-jobs.slice", "CPUWeight=" + weight, "IOWeight=" + weight}
}

// prepareJobSlices readies the slices a job in place or a VM runs in.
func prepareJobSlices(desktop bool) {
	ensureJobSlices()
	setDesktopSlice(desktop)
}
