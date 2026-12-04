//go:build !windows

package worker

import (
	"bytes"
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestJobTreeTakesDescendantsAndTheProcessGroup(t *testing.T) {
	procs := []procEntry{
		{1, 0, 1},       // init
		{100, 1, 100},   // the job's shell
		{101, 100, 100}, // make
		{102, 101, 102}, // a compiler in a group of its own
		{103, 102, 102}, // its child
		{104, 1, 100},   // a daemon left in the job's group, its parent gone
		{200, 1, 200},   // someone else's
		{201, 200, 200},
	}
	got := jobTree(procs, 100)
	if want := []int{100, 101, 102, 103, 104}; !slices.Equal(got, want) {
		t.Fatalf("tree %v, want %v", got, want)
	}
	// The shell gone: what is left in its group is still the job's.
	if got := jobTree(procs[2:], 100); !slices.Equal(got, []int{101, 102, 103, 104}) {
		t.Fatalf("tree without its root: %v", got)
	}
	if got := jobTree(procs, 999); len(got) != 0 {
		t.Fatalf("a job that is gone: %v", got)
	}
}

func TestParsePSProcs(t *testing.T) {
	got := parsePSProcs("    1     0     1\n  412     1   412\nbad line\n  413   412   412\n")
	want := []procEntry{{1, 0, 1}, {412, 1, 412}, {413, 412, 412}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}

// fakeProcs makes the machine's processes, and each one's memory in KB,
// what the test says.
func fakeProcs(t *testing.T, procs []procEntry, memKB func() map[int]int64) {
	t.Helper()
	oldList, oldMem := capProcs, capProcsMemKB
	capProcs = func() ([]procEntry, error) { return procs, nil }
	capProcsMemKB = func(pids []int) map[int]int64 {
		all, out := memKB(), map[int]int64{}
		for _, p := range pids {
			if kb, ok := all[p]; ok {
				out[p] = kb
			}
		}
		return out
	}
	// Its made-up pids are no real processes' (containerclients.go).
	oldNames := procNames
	procNames = func([]int) []string { return nil }
	t.Cleanup(func() { capProcs, capProcsMemKB, procNames = oldList, oldMem, oldNames })
}

func TestTreeCapStopsTheJobAtItsCap(t *testing.T) {
	fastOOMPoll(t)
	var mu sync.Mutex
	used := int64(300 << 10) // 300 MB in the job's shell
	fakeProcs(t, []procEntry{{1, 0, 1}, {50, 1, 50}, {60, 50, 60}, {61, 60, 60}, {70, 1, 70}},
		func() map[int]int64 {
			mu.Lock()
			defer mu.Unlock()
			// Someone else's 8 GB never counts toward the job.
			return map[int]int64{50: 100 << 10, 60: used, 61: 200 << 10, 70: 8 << 20}
		})
	var out bytes.Buffer
	killed := make(chan []int, 1)
	tc := &treeCap{root: 50, memMB: 1024, out: &out, done: make(chan struct{}),
		kill: func(root int, pids []int) { killed <- pids }}
	for range 3 {
		if tc.sample() {
			t.Fatal("stopped below its cap")
		}
	}
	mu.Lock()
	used = 800 << 10 // 100 + 800 + 200 MB: past 1 GB
	mu.Unlock()
	if !tc.sample() {
		t.Fatal("not stopped at its cap")
	}
	if got := <-killed; !slices.Equal(got, []int{50, 60, 61}) {
		t.Fatalf("killed %v", got)
	}
	peak, n := tc.peakMB, tc.killed
	if peak != 1100 || n != 3 {
		t.Fatalf("peak %d MB, %d killed", peak, n)
	}
	if out.String() != "\ntakt: this job's processes used 1.1 GB, its whole 1G memory cap: Takt stopped them\n" {
		t.Fatalf("log: %q", out.String())
	}
}

func TestTreeCapWithoutACapOnlyKeepsThePeak(t *testing.T) {
	fakeProcs(t, []procEntry{{50, 1, 50}}, func() map[int]int64 { return map[int]int64{50: 5 << 20} })
	tc := &treeCap{root: 50, done: make(chan struct{}), kill: func(int, []int) { t.Fatal("killed with no cap") }}
	if tc.sample() || tc.peakMB != 5120 {
		t.Fatalf("peak %d", tc.peakMB)
	}
}

// A --here job without a systemd scope (a Mac) that outgrows its cap is
// stopped by the worker, every process of it, and ends as a cap hit as on
// Linux. Its processes are real; their memory is said to be 2 GB each.
func TestExecStopsAPlainJobAtItsCap(t *testing.T) {
	fastOOMPoll(t)
	oldScopes := systemdScopes
	systemdScopes = func() bool { return false }
	t.Cleanup(func() { systemdScopes = oldScopes })
	oldMem := capProcsMemKB
	// The cap check may run before the shell has started both sleeps; a
	// tree of one process over the cap is stopped alone, and this test is
	// about stopping every process of it. So the memory counts only once
	// the whole tree (the shell and its two sleeps) is there.
	capProcsMemKB = func(pids []int) map[int]int64 {
		out := map[int]int64{}
		if len(pids) < 3 {
			return out
		}
		for _, p := range pids {
			out[p] = 2 << 20
		}
		return out
	}
	t.Cleanup(func() { capProcsMemKB = oldMem })
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{JobID: "tree-cap-test", Command: `sleep 30 & sleep 30; echo survived`,
		WorkDir: t.TempDir(), MemMB: 1024, TimeoutSec: 20}, &out)
	if res.ExitCode != 137 || res.FailReason != "killed: memory cap 1G reached" || res.OOMKills < 2 || res.PeakMemMB < 1024 {
		t.Fatalf("got %+v: %s", res, out.String())
	}
	if strings.Contains(out.String(), "survived") || !strings.Contains(out.String(), "its whole 1G memory cap: Takt stopped them") {
		t.Fatalf("log: %q", out.String())
	}
}

// A real plain-process job on a Mac that allocates past its cap is stopped
// there. It uses the memory for real, so it runs only when asked for, on a
// machine that can spare it.
func TestExecStopsARealPlainJobAtItsCap(t *testing.T) {
	if os.Getenv("TAKT_REAL_CAP_TEST") == "" {
		t.Skip("set TAKT_REAL_CAP_TEST=1 to have a job use 400 MB for real")
	}
	if systemdScopes() {
		t.Skip("here jobs run in scopes the kernel caps")
	}
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{JobID: "real-tree-cap-test",
		Command: `perl -e '$x = "a" x 400_000_000; sleep 30'; echo survived`,
		WorkDir: t.TempDir(), MemMB: 128, TimeoutSec: 60}, &out)
	t.Logf("result %+v\n%s", res, out.String())
	if res.ExitCode != 137 || !strings.HasPrefix(res.FailReason, "killed: memory cap 128M reached") || strings.Contains(out.String(), "survived") {
		t.Fatalf("got %+v: %s", res, out.String())
	}
}
