//go:build !windows

package worker

import (
	"context"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/filelock"
	"takt.now/takt/internal/paths"
)

// A container job runs on as many CPUs as it reserved (docker
// --cpuset-cpus), so nproc, Ruby's Etc.nprocessors, Node's
// os.availableParallelism() and the like count those, and a tool that
// starts a worker per core starts as many as the job reserved. Each job
// gets the CPUs the fewest other job containers on this Docker engine use
// now, read from the containers themselves, so nothing is left to clean
// up; a lock keeps two jobs starting at once from picking the same ones.

// cpusetLockPath is the lock jobs take while they pick their CPUs and
// create their container.
func cpusetLockPath() string { return filepath.Join(paths.DefaultCacheDir(), "cpuset.lock") }

// lockCPUs takes the lock; release it once the container is created.
var lockCPUs = func() func() {
	unlock, err := filelock.Lock(cpusetLockPath())
	if err != nil {
		return func() {}
	}
	return unlock
}

// engineCPUs is how many CPUs the Docker engine has (0 when unknown).
var engineCPUs = func(ctx context.Context) int {
	out, err := docker(ctx, "info", "--format", "{{.NCPU}}")
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(out))
	return n
}

// jobCPUsets lists the cpusets of the job containers running on the engine.
var jobCPUsets = func(ctx context.Context) []string {
	ids, err := docker(ctx, "ps", "-q", "--filter", "label=takt.job")
	if err != nil || strings.TrimSpace(ids) == "" {
		return nil
	}
	out, err := docker(ctx, append([]string{"inspect", "--format", "{{.HostConfig.CpusetCpus}}"}, strings.Fields(ids)...)...)
	if err != nil {
		return nil
	}
	return strings.Split(out, "\n")
}

// jobCPUset picks the cpuset for a job that reserved cores, "" when it
// should see every CPU: it reserved none, or as many as there are, or the
// engine can't say how many it has.
func jobCPUset(ctx context.Context, cores int) string {
	if cores <= 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	total := engineCPUs(ctx)
	if total <= 0 || cores >= total {
		return ""
	}
	return formatCPUset(pickCPUs(cores, total, jobCPUsets(ctx)))
}

// pickCPUs picks n of total CPUs, those the fewest of the given cpusets
// hold first, then the lowest numbered.
func pickCPUs(n, total int, taken []string) []int {
	use := make([]int, total)
	for _, s := range taken {
		for _, c := range parseCPUset(s) {
			if c >= 0 && c < total {
				use[c]++
			}
		}
	}
	cpus := make([]int, total)
	for i := range cpus {
		cpus[i] = i
	}
	sort.SliceStable(cpus, func(a, b int) bool { return use[cpus[a]] < use[cpus[b]] })
	picked := append([]int(nil), cpus[:n]...)
	sort.Ints(picked)
	return picked
}

// parseCPUset reads a cpuset list ("0-3,6") into its CPUs.
func parseCPUset(s string) []int {
	var out []int
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a {
				continue
			}
		}
		for c := a; c <= b; c++ {
			out = append(out, c)
		}
	}
	return out
}

// formatCPUset writes sorted CPUs as a cpuset list: "0-3,6".
func formatCPUset(cpus []int) string {
	var parts []string
	for i := 0; i < len(cpus); {
		j := i
		for j+1 < len(cpus) && cpus[j+1] == cpus[j]+1 {
			j++
		}
		if j == i {
			parts = append(parts, strconv.Itoa(cpus[i]))
		} else {
			parts = append(parts, strconv.Itoa(cpus[i])+"-"+strconv.Itoa(cpus[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}
