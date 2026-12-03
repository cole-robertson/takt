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

func writeMaxEvents(t *testing.T, dir string, max int64) {
	t.Helper()
	events := fmt.Sprintf("low 0\nhigh 0\nmax %d\noom 0\noom_kill 0\noom_group_kill 0\n", max)
	if err := os.WriteFile(filepath.Join(dir, "memory.events"), []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fastCapStall makes "stuck" take 40ms of stalling instead of 2 minutes.
func fastCapStall(t *testing.T) {
	t.Helper()
	oldFor, oldCheck, oldRate := capStallFor, capStallCheck, capStallMaxPerSec
	capStallFor, capStallCheck, capStallMaxPerSec = 40*time.Millisecond, 5*time.Millisecond, 10
	t.Cleanup(func() { capStallFor, capStallCheck, capStallMaxPerSec = oldFor, oldCheck, oldRate })
}

func TestCapStallNeedsPressureAndTheCapReachedAgainAndAgain(t *testing.T) {
	dir := t.TempDir()
	s := &capStall{memMB: 2048, origin: MemDefault, kill: func() {}}
	t0 := time.Unix(1000, 0)
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

	// Stalling, at its cap thousands of times a second, for under 2 minutes: not yet.
	writePSI(t, dir, 33, 31)
	writeMaxEvents(t, dir, 1000)
	if s.check(dir, at(0)) {
		t.Fatal("stuck at once")
	}
	writeMaxEvents(t, dir, 300000)
	if s.check(dir, at(60)) {
		t.Fatal("stuck after a minute")
	}
	// The pressure eases: the stretch starts over.
	writePSI(t, dir, 5, 12)
	if s.check(dir, at(90)) {
		t.Fatal("stuck while it eased")
	}
	writePSI(t, dir, 33, 31)
	writeMaxEvents(t, dir, 400000)
	if s.check(dir, at(100)) || s.check(dir, at(200)) {
		t.Fatal("stuck before 2 minutes of stalling")
	}
	writeMaxEvents(t, dir, 3000000)
	if !s.check(dir, at(225)) {
		t.Fatal("not stuck after 2 minutes stalling at its cap")
	}
	if s.check(dir, at(300)) {
		t.Fatal("found stuck twice")
	}
}

func TestCapStallIgnoresPressureAwayFromTheCap(t *testing.T) {
	// The machine is short of memory and the job waits with it, but it
	// reaches its own cap only now and then (a build reclaiming its cache):
	// not a job stuck at its cap.
	dir := t.TempDir()
	s := &capStall{memMB: 4096, kill: func() {}}
	writePSI(t, dir, 40, 35)
	writeMaxEvents(t, dir, 10)
	t0 := time.Unix(1000, 0)
	for sec := 0; sec <= 600; sec += 5 {
		if sec == 300 {
			writeMaxEvents(t, dir, 200)
		}
		if s.check(dir, t0.Add(time.Duration(sec)*time.Second)) {
			t.Fatalf("stuck at %ds with its cap reached 190 times", sec)
		}
	}
}

func TestCapStallSaysWhyItHadThatCap(t *testing.T) {
	stalled := func(c capStall) *capStall {
		c.stuck, c.psi60, c.stalled, c.kill = true, 33.4, 2*time.Minute+3*time.Second, func() {}
		return &c
	}
	def := stalled(capStall{memMB: 2048, origin: MemDefault})
	if got, want := def.logLine(), "takt: this job is stuck at its 2G memory cap (it asked for no --mem, so it got the 2 GB default): for 2m3s its processes waited for memory 33% of the time, reclaiming at the cap with none killed. Takt stops it and treats it as a cap hit; ask --mem 3G"; got != want {
		t.Fatalf("log line\n got %q\nwant %q", got, want)
	}
	if got, want := def.failReason(), "killed: memory cap 2G reached (stuck at it, none killed; it asked for no --mem, so it got the 2 GB default; ask --mem 3G)"; got != want {
		t.Fatalf("fail reason\n got %q\nwant %q", got, want)
	}
	for _, c := range []struct {
		s    *capStall
		want string
	}{
		{stalled(capStall{memMB: 2048, askedMB: 2048, origin: MemAsked}), "(it asked 2G)"},
		{stalled(capStall{memMB: 3072, askedMB: 2048, origin: MemAsked}), "(it asked 2G and got 3G)"},
		{stalled(capStall{memMB: 2560, origin: MemLearned}), "(it asked for no --mem, so Takt sized it from its earlier runs)"},
		{stalled(capStall{memMB: 3072}), "stuck at its 3G memory cap: for"},
	} {
		if line := c.s.logLine(); !strings.Contains(line, c.want) {
			t.Errorf("%q lacks %q", line, c.want)
		}
	}
}

func TestSettleCapStallMakesItACapHit(t *testing.T) {
	s := &capStall{memMB: 2048, origin: MemDefault, stuck: true}
	res := ExecResult{ExitCode: 143, InfraError: "signal exit 143", PeakMemMB: 1900}
	settleCapStall(&res, s)
	if res.ExitCode != 137 || res.InfraError != "" || res.PeakMemMB != 2048 {
		t.Fatalf("got %+v", res)
	}
	// The coordinator retries a cap hit with more memory by this prefix.
	if !strings.HasPrefix(res.FailReason, "killed: memory cap 2G reached (stuck at it") {
		t.Fatalf("fail reason %q", res.FailReason)
	}
	// Not stuck: the result stands.
	ok := ExecResult{ExitCode: 0}
	settleCapStall(&ok, &capStall{memMB: 2048})
	settleCapStall(&ok, nil)
	if ok.ExitCode != 0 || ok.FailReason != "" {
		t.Fatalf("got %+v", ok)
	}
}

func TestWatchMemCapStopsAJobStuckAtItsCap(t *testing.T) {
	fastOOMPoll(t)
	fastCapStall(t)
	dir := fakeCgroup(t, t.TempDir(), 0)
	writePSI(t, dir, 33, 31)
	writeMaxEvents(t, dir, 0)
	var killed atomic.Int32
	var out bytes.Buffer
	log := &lockedWriter{w: &out}
	s := newCapStall(ExecRequest{MemMB: 2048, MemOrigin: MemDefault}, func() { killed.Add(1) })
	w := watchMemCap(func() string { return dir }, 2048, log, s, nil)
	// While it runs, its cgroup is a job's in the machine's pressure.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, found := runningJobCgroups.Load(filepath.Clean(dir)); found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the job's cgroup was never counted as a job's")
		}
		time.Sleep(5 * time.Millisecond)
	}
	var n int64
	for killed.Load() == 0 {
		n += 100000
		writeMaxEvents(t, dir, n)
		if time.Now().After(deadline) {
			t.Fatalf("never stopped; log %q", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.stop(0)
	if !w.stuck() {
		t.Fatal("not stuck after it was stopped")
	}
	if killed.Load() != 1 {
		t.Fatalf("stopped %d times", killed.Load())
	}
	if !strings.Contains(out.String(), "takt: this job is stuck at its 2G memory cap (it asked for no --mem, so it got the 2 GB default)") {
		t.Fatalf("log %q", out.String())
	}
	if _, found := runningJobCgroups.Load(filepath.Clean(dir)); found {
		t.Fatal("its cgroup still counts as a running job's")
	}
}

func TestWatchMemCapLeavesAJobAtEaseAlone(t *testing.T) {
	fastOOMPoll(t)
	fastCapStall(t)
	dir := fakeCgroup(t, t.TempDir(), 0)
	writePSI(t, dir, 2, 1)
	writeMaxEvents(t, dir, 5)
	var killed atomic.Int32
	w := watchMemCap(func() string { return dir }, 2048, nil, newCapStall(ExecRequest{MemMB: 2048}, func() { killed.Add(1) }), nil)
	time.Sleep(150 * time.Millisecond)
	w.stop(0)
	if w.stuck() || killed.Load() != 0 {
		t.Fatal("a job at ease was stopped")
	}
	if newCapStall(ExecRequest{}, func() {}) != nil {
		t.Fatal("a job without a cap is watched for being stuck at it")
	}
}
