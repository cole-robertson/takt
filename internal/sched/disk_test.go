package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func diskMachine(freeGB, idleGB uint64) model.Machine {
	return model.Machine{Name: "w", OS: "linux", Cores: 64, MemTotalMB: 256 << 10, MemAvailMB: 250 << 10, Online: true,
		Features: []string{"docker"}, Docker: &model.DockerEngine{CPUs: 64, MemMB: 256 << 10},
		WorkDisk: &model.VMDisk{Name: "disk", FreeBytes: freeGB << 30, IdleBytes: idleGB << 30, SizeBytes: 500 << 30, At: time.Now()}}
}

// Twenty builds, each let in while a tenth of the disk was free, filled it.
func TestAJobWaitsWhenTheRunningOnesWillFillTheDisk(t *testing.T) {
	now := time.Now()
	history := map[string]model.HistoryStats{"b": {Project: "app", Kind: "app: build", Machine: "w", Samples: 5, P50Sec: 1000, DiskMB: 20 << 10, DiskRuns: 5, PeakMemMB: 1024, P95MemMB: 1024, P50MemMB: 1024, SizeRuns: 5}}
	history["f"] = model.HistoryStats{Project: "app", Kind: "app: fmt", Machine: "w", Samples: 5, P50Sec: 5, DiskMB: 1, DiskRuns: 5}
	job := model.Job{Project: "app", Kind: "app: build", SnapshotRef: "abc", Container: &model.Container{}, Needs: model.Needs{Cores: 1}}
	need := EffectiveNeeds(job, history)
	if need.DiskMB != 20<<10 {
		t.Fatalf("a build is expected to add %d MB", need.DiskMB)
	}
	running := func(n int, age time.Duration) []model.Job {
		var out []model.Job
		for i := range n {
			r := job
			r.ID, r.State, r.Machine, r.StartedAt = string(rune('a'+i)), model.StateRunning, "w", now.Add(-age)
			out = append(out, r)
		}
		return out
	}
	for _, c := range []struct {
		name       string
		free, idle uint64
		running    []model.Job
		job        model.Job
		waits      bool
	}{
		// 500 GB with 50 kept free: 130 free is room for four builds of 20.
		{"room for a fourth", 130, 0, running(3, 0), job, false},
		{"no room for a fifth", 130, 0, running(4, 0), job, true},
		{"idle build folders make room", 130, 100, running(4, 0), job, false},
		{"the running ones are nearly done", 130, 0, running(4, 900*time.Second), job, false},
		{"the running ones built long ago", 55, 0, running(4, time.Hour), job, false},
		{"one that adds next to nothing", 130, 0, running(4, 0), model.Job{Project: "app", Kind: "app: fmt", SnapshotRef: "abc", Container: &model.Container{}, Needs: model.Needs{Cores: 1, MemMB: 512}}, false},
		{"alone it starts, however big", 55, 0, nil, job, false},
		{"one that builds nothing", 130, 0, running(4, 0), model.Job{Project: "app", Kind: "app: lint", SnapshotRef: "abc", Container: &model.Container{}, Needs: model.Needs{Cores: 1, MemMB: 512}}, false},
		{"one that runs in its person's folder", 130, 0, running(4, 0), model.Job{Project: "app", Kind: "app: build", Here: true, Needs: model.Needs{Cores: 1, MemMB: 512}}, false},
	} {
		m := diskMachine(c.free, c.idle)
		u := UsageOf([]model.Machine{m}, c.running, history, now)["w"]
		r := Refuse(m, u, c.job, EffectiveNeeds(c.job, history), now)
		if c.waits != strings.Contains(r.State, "of disk left beside what its jobs still build") || c.waits && (!r.Busy || r.Need != "20 GB") {
			t.Errorf("%s: %+v", c.name, r)
		}
		if !c.waits && r != (Refusal{}) {
			t.Errorf("%s: refused for something else: %+v", c.name, r)
		}
	}

	// Placed in one planning round, before any of them wrote a byte.
	m, u := diskMachine(130, 0), Usage{}
	placed := 0
	for refuseDisk(m, u, job, need) == (Refusal{}) && placed < 20 {
		u = u.add(m, job, need, 1)
		placed++
	}
	if placed != 4 {
		t.Errorf("%d builds placed at once in room for four", placed)
	}
}

// A server started under a new name, similar to builds, must not hold a small
// disk back for as long as it runs.
func TestALongRunWithNoHistoryStopsHoldingDisk(t *testing.T) {
	j := model.Job{Project: "app", Kind: "app: new server"}
	if got := diskToComeMB(j, 8000, 0, nil); got != 8000 {
		t.Errorf("as it starts: %d MB", got)
	}
	if got := diskToComeMB(j, 8000, 2*time.Hour, nil); got != 0 {
		t.Errorf("after two hours: %d MB", got)
	}
}

// Tests of one suite under names that vary per run learn from each other.
func TestANewJobIsExpectedToAddWhatSimilarOnesDid(t *testing.T) {
	history := map[string]model.HistoryStats{}
	for i, mb := range []int{4000, 5000, 6000, 7000} {
		k := string(rune('a' + i))
		history[k] = model.HistoryStats{Project: "app", Kind: "app: test " + k, Family: "cargo test", DiskMB: mb, DiskRuns: 1}
	}
	history["other"] = model.HistoryStats{Project: "other", Kind: "x", Family: "cargo test", DiskMB: 90000, DiskRuns: 9}
	j := model.Job{Project: "app", Kind: "app: test new", Family: "cargo test"}
	if got := diskNeedMB(j, history); got != 6250 {
		t.Errorf("a new test: %d MB", got)
	}
	j.Family = "cargo doc"
	if got := diskNeedMB(j, history); got != 0 {
		t.Errorf("another command: %d MB", got)
	}
}
