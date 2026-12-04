package install

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// macLaunchAgents are the LaunchAgents a per-user install on a Mac runs:
// the coordinator, the worker, and the Linux VM's `tart run`, which the
// worker starts in an agent of its own so the VM outlives its restarts.
// takt uninstall boots out and removes each one.
var macLaunchAgents = []string{"now.takt.coordinator", "now.takt.worker", "now.takt.linuxvm"}

// diskUsageKB is how much disk dir takes, in KB, by du (VM disks are
// sparse, so their own sizes say more than they use); -1 when du can't
// tell.
func diskUsageKB(dir string) int64 {
	out, err := exec.Command("du", "-sk", dir).Output()
	if err != nil {
		return -1
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return -1
	}
	n, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// tartNote says Tart's VM images stay, and how much disk they take, so the
// person knows whether removing them matters.
func tartNote(kb int64) string {
	size := ""
	switch {
	case kb >= 1<<20:
		size = fmt.Sprintf(" (%.1f GB)", float64(kb)/float64(1<<20))
	case kb >= 1<<10:
		size = fmt.Sprintf(" (%d MB)", kb>>10)
	}
	return "Tart's VM images in ~/.tart stay" + size + ": rm -rf ~/.tart removes them"
}
