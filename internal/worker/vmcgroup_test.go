//go:build !windows

package worker

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A container job on a Mac or a Windows machine runs in Takt's Linux VM,
// where the host's worker can't read its cgroup. The VM's own runner
// (`takt worker vm-container`) runs it with runInContainer, which watches
// the container's cgroup from inside the VM as a Linux worker does, and
// its log (stderr) and result (stdout) go back to the host. These are the
// two layouts it finds there: the Mac's Ubuntu VM runs Docker under
// systemd, Windows' Alpine distro runs dockerd with no init (cgroupfs).
func TestVMContainerCgroupsAreWatchedForKillsAndStalls(t *testing.T) {
	for name, layout := range map[string]string{
		"mac linux vm (systemd driver)": "system.slice/docker-%s.scope",
		"wsl distro (cgroupfs driver)":  "docker/%s",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			old := cgroupRoot
			cgroupRoot = root
			t.Cleanup(func() { cgroupRoot = old })
			id := "f00dfeed0123"
			dir := fakeCgroup(t, filepath.Join(root, strings.Replace(layout, "%s", id, 1)), 0)
			if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := cgroupDirFor(id); got != dir {
				t.Fatalf("found %q, want %q", got, dir)
			}
			fastOOMPoll(t)
			fastCapStall(t)
			writePSI(t, dir, 40, 35)
			var killed atomic.Int32
			var out bytes.Buffer
			log := &lockedWriter{w: &out}
			stall := newCapStall(ExecRequest{MemMB: 2048, MemOrigin: MemAsked}, func() { killed.Add(1) })
			w := watchMemCap(func() string { return cgroupDirFor(id) }, 2048, log, stall, nil)
			deadline := time.Now().Add(5 * time.Second)
			var n int64
			for killed.Load() == 0 { // a test worker killed at the cap, and the rest thrash there
				n += 100000
				events := fmt.Sprintf("low 0\nhigh 0\nmax %d\noom 1\noom_kill 1\noom_group_kill 0\n", n)
				if err := os.WriteFile(filepath.Join(dir, "memory.events"), []byte(events), 0o644); err != nil {
					t.Fatal(err)
				}
				if time.Now().After(deadline) {
					t.Fatalf("never stopped; log %q", out.String())
				}
				time.Sleep(5 * time.Millisecond)
			}
			kills := w.stop(readOOMKills(cgroupDirFor(id)))
			res := ExecResult{ExitCode: 137}
			settleOOMKills(&res, kills, 2048, log)
			settleCapStall(&res, stall)
			if !strings.Contains(out.String(), "takt: 1 process in this job was killed at its memory cap (2G)") ||
				!strings.Contains(out.String(), "takt: this job is stuck at its 2G memory cap") {
				t.Fatalf("log %q", out.String())
			}
			if !strings.HasPrefix(res.FailReason, "killed: memory cap 2G reached (") || res.OOMKills != 1 {
				t.Fatalf("result %+v", res)
			}
		})
	}
}
