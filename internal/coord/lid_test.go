package coord

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// A worker says its lid closed and opened over HTTPS, with its token: the
// machine shows asleep (lid closed), then takes jobs again.
func TestAWorkerReportsItsLidOverHTTPS(t *testing.T) {
	c, cfg := remoteFleet(t)
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Online: true, Cores: 12})
	if u, err := worker.ReportLid(cfg, true); err != nil || u == "" {
		t.Fatalf("report the lid closed: %q %v", u, err)
	}
	m, _, _ := c.store.GetMachine("gpubox")
	if !m.LidClosed || !m.Asleep() || m.MachineState() != model.StateAsleep {
		t.Fatalf("after the lid closed: %+v", m)
	}
	since := m.AsleepSince
	// Said twice (the report, then a probe): it stays asleep since the first.
	if _, err := worker.ReportLid(cfg, true); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := c.store.GetMachine("gpubox"); !again.AsleepSince.Equal(since) {
		t.Fatalf("a second report moved its sleep from %v to %v", since, again.AsleepSince)
	}
	if _, err := worker.ReportLid(cfg, false); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); m.LidClosed || m.Asleep() {
		t.Fatalf("after the lid opened: %+v", m)
	}
	// Another token can't say anything of it.
	bad := cfg
	bad.Token = "nope"
	if _, err := worker.ReportLid(bad, true); err == nil {
		t.Fatal("an unknown token reported a lid")
	}
	if m, _, _ := c.store.GetMachine("gpubox"); m.LidClosed {
		t.Fatal("an unknown token closed gpubox's lid")
	}
}

// A lid report that never arrived (Windows slept first) comes with the
// next probe; a closed lid outlasts a reconnect and NotAsleepAfter, Takt
// never wakes it, and the probe that says it opened makes it take jobs.
func TestAProbeCarriesTheLidAndTaktNeverWakesAClosedOne(t *testing.T) {
	c, _, woke := powerCoord(t)
	var closed atomic.Bool
	c.probeFn = func(ctx context.Context, m model.Machine) (model.Machine, error) {
		m, err := idleProbe(ctx, m)
		m.LidClosed = closed.Load()
		return m, err
	}
	_ = c.store.UpsertMachine(model.Machine{Name: "laptop", OS: "windows", Online: true, Cores: 8, Power: ready(), AutoSleep: true})
	closed.Store(true)
	lt, _, _ := c.store.GetMachine("laptop")
	if err := c.probeRemote(lt, false); err != nil {
		t.Fatal(err)
	}
	m, _, _ := c.store.GetMachine("laptop")
	if !m.LidClosed || !m.Asleep() {
		t.Fatalf("a probe with the lid closed: %+v", m)
	}
	// Long past NotAsleepAfter, still answering: the lid keeps it asleep.
	m.AsleepSince = time.Now().Add(-time.Hour)
	_ = c.store.UpsertMachine(m)
	if err := c.probeRemote(m, false); err != nil {
		t.Fatal(err)
	}
	if m, _, _ = c.store.GetMachine("laptop"); !m.Asleep() {
		t.Fatalf("a closed lid was taken for a sleep that never happened: %+v", m)
	}
	// It reconnects with its lid still closed: asleep until a probe says otherwise.
	connected := time.Now()
	c.linkConnected("laptop", link.Hello{Machine: "laptop", OS: "windows", Arch: "amd64"})
	waitFor(t, "the probe a connect starts", 10*time.Second, func() bool {
		m, _, _ := c.store.GetMachine("laptop")
		return !m.LastProbeAt.Before(connected)
	})
	if m, _, _ = c.store.GetMachine("laptop"); !m.Asleep() || !m.LidClosed {
		t.Fatalf("a reconnect woke a machine whose lid is closed: %+v", m)
	}
	// Queued work it could run never wakes it, and neither does a Wake.
	m.Online = false
	job := model.Job{ID: "j", Needs: model.Needs{Cores: 1, MemMB: 256, Features: []string{"windows"}}}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{m}, nil, []model.Job{job}, nil, time.Now())
	c.mu.Unlock()
	if n := got(woke); n != "" {
		t.Fatalf("Takt woke %s with its lid closed", n)
	}
	if _, err := c.Wake(context.Background(), "laptop"); err == nil || !strings.Contains(err.Error(), "lid is closed") {
		t.Fatalf("waking a machine whose lid is closed: %v", err)
	}
	closed.Store(false)
	if err := c.probeRemote(m, false); err != nil {
		t.Fatal(err)
	}
	if m, _, _ = c.store.GetMachine("laptop"); m.LidClosed || m.Asleep() || !m.Online {
		t.Fatalf("a probe with the lid open: %+v", m)
	}
}
