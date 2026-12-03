//go:build !windows

package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// A --here job that runs docker build or docker run does its work in the
// container engine's processes, not its own: the worker measures only the
// client ("used 12M"), and sizing would learn that. The worker notes when
// a job's processes include a container client, and the coordinator then
// learns no size from the run and says its containers weren't counted.

// containerClients are the programs whose work runs in a container
// engine's processes rather than their own.
var containerClients = map[string]bool{
	"docker": true, "com.docker.cli": true, "docker-compose": true,
	"podman": true, "nerdctl": true, "buildah": true, "buildctl": true,
}

// procNames are the program names of pids (a process gone since is left
// out); tests replace it.
var procNames = func(pids []int) []string {
	var out, rest []string
	for _, p := range pids {
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(p) + "/comm"); err == nil {
			out = append(out, strings.TrimSpace(string(b)))
		} else {
			rest = append(rest, strconv.Itoa(p))
		}
	}
	if len(rest) == 0 {
		return out
	}
	// No /proc (a Mac): ps names them, by their path.
	raw, _ := exec.Command("ps", "-o", "comm=", "-p", strings.Join(rest, ",")).Output()
	for _, l := range strings.Split(string(raw), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, filepath.Base(l))
		}
	}
	return out
}

// runsContainerClient says whether any of pids is a container client.
func runsContainerClient(pids []int) bool {
	if len(pids) == 0 {
		return false
	}
	for _, n := range procNames(pids) {
		if containerClients[n] {
			return true
		}
	}
	return false
}

// cgroupPIDs are the processes in the cgroup at dir.
func cgroupPIDs(dir string) []int {
	if dir == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return nil
	}
	var out []int
	for _, f := range strings.Fields(string(b)) {
		if p, err := strconv.Atoi(f); err == nil {
			out = append(out, p)
		}
	}
	return out
}
