package coord

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// holdFleet stores the 2026-11-30 fleet: the coordinator's machine awake
// with 22 of 24 cores reserved and an idle CPU, flow asleep with auto-sleep
// on, and a 6-core job that fits chalk only by overcommitting.
func holdFleet(t *testing.T, c *Coordinator) model.Job {
	t.Helper()
	now := time.Now()
	local, _, _ := c.store.GetMachine("local")
	local.Online, local.AsleepSince = true, time.Time{}
	local.Cores, local.CPUUsePct, local.MemTotalMB, local.MemAvailMB, local.MemPSI = 24, 5, 61440, 50000, 0
	local.Constraints = model.Constraints{}
	local.Features = append(local.Features, "linux")
	if err := c.store.UpsertMachine(local); err != nil {
		t.Fatal(err)
	}
	flow := model.Machine{Name: "flow", OS: "linux", Link: true, Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000,
		Features: []string{"linux"}, Power: ready(), AutoSleep: true, AsleepSince: now.Add(-time.Hour)}
	if err := c.store.UpsertMachine(flow); err != nil {
		t.Fatal(err)
	}
	busy := model.Job{ID: "busy", Machine: "local", State: model.StateRunning, Detached: true, StartedAt: now,
		Needs: model.Needs{Cores: 22, MemMB: 4096}, Command: "true"}
	job := model.Job{ID: "cww", Kind: "cww-ci", State: model.StateQueued, Detached: true, CreatedAt: now, Priority: model.PriorityCheck,
		Needs: model.Needs{Cores: 6, MemMB: 2048}, Command: "true", LogPath: t.TempDir() + "/cww.log"}
	for _, j := range []model.Job{busy, job} {
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
	}
	return job
}

func TestAJobWaitsForAWakeInsteadOfOvercommittingAndSaysSo(t *testing.T) {
	c, _, woke := powerCoord(t)
	job := holdFleet(t, c)

	c.scheduleTick()
	if got(woke) != "flow" {
		t.Fatal("flow wasn't woken for a job that fits it without overcommitting")
	}
	j, _, _ := c.store.GetJob(job.ID)
	if j.State != model.StateQueued {
		t.Fatalf("the job didn't wait for flow: %s on %s", j.State, j.Machine)
	}
	st, err := c.Status()
	if err != nil {
		t.Fatal(err)
	}
	var reason string
	for _, q := range st.Queued {
		if q.ID == job.ID {
			reason = q.WaitReason
		}
	}
	local, _, _ := c.store.GetMachine("local")
	if reason != "waking flow (fits without overcommitting "+machineLabelFor(local)+")" {
		t.Fatalf("wait reason %q", reason)
	}
}

func TestAJobOvercommitsOnceTheWakeDeadlinePasses(t *testing.T) {
	c, _, woke := powerCoord(t)
	job := holdFleet(t, c)
	c.scheduleTick()
	if got(woke) != "flow" {
		t.Fatal("flow wasn't woken")
	}
	// Three minutes on, flow still hasn't dialed in.
	c.mu.Lock()
	c.wakeSince["flow"] = time.Now().Add(-WakeTimeout - time.Second)
	c.mu.Unlock()
	c.scheduleTick()
	j, _, _ := c.store.GetJob(job.ID)
	if j.Machine != "local" && !slices.Contains(j.TriedMachines, "local") {
		t.Fatalf("the job didn't fall back to overcommitting local: %s on %q", j.State, j.Machine)
	}
	c.mu.Lock()
	_, held := c.held[job.ID]
	c.mu.Unlock()
	if held {
		t.Fatal("the job still reads as waiting for flow")
	}
}

func TestAWakeThatFailsStopsTheWaitAtOnce(t *testing.T) {
	c, _, _ := powerCoord(t)
	failed := make(chan struct{}, 1)
	c.wakeFn = func(context.Context, string) (time.Duration, error) {
		defer func() { failed <- struct{}{} }()
		return 0, errors.New("flow is on another network")
	}
	holdFleet(t, c)
	c.scheduleTick()
	select {
	case <-failed:
	case <-time.After(time.Second):
		t.Fatal("flow wasn't woken")
	}
	deadline := time.Now().Add(time.Second)
	for {
		c.mu.Lock()
		gaveUp := c.wakeGaveUpLocked(time.Now())["flow"]
		c.mu.Unlock()
		if gaveUp {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a failed wake still holds jobs for flow")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAMachineThatCameBackIsWokenAfreshNextTime(t *testing.T) {
	c, _, _ := powerCoord(t)
	now := time.Now()
	flow := model.Machine{Name: "flow", Online: true, Power: ready(), AutoSleep: true}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wakeSince = map[string]time.Time{"flow": now.Add(-time.Minute), "mac-mini": now.Add(-wakeRetryAfter)}
	c.powerTickLocked([]model.Machine{flow, {Name: "mac-mini", AutoSleep: true, Power: ready(), AsleepSince: now}}, nil, nil, nil, now)
	if len(c.wakeSince) != 0 {
		t.Fatalf("stale wake deadlines kept: %v", c.wakeSince)
	}
}
