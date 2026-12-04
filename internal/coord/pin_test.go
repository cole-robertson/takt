package coord

import (
	"context"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// takt run --machine sends a job to one machine, to test it. Anyone may;
// a machine that is not used takes one only from the coordinator's machine,
// where whoever tests it sits. The refusals say what to do instead.
func TestRunOnOneMachineByName(t *testing.T) {
	now := time.Now()
	spare := model.Machine{Name: "spare", Online: true, Cores: 4, MemTotalMB: 8192, MemAvailMB: 8000, Features: []string{"linux"}, PausedSince: now.Add(-time.Minute)}
	gpubox := model.Machine{Name: "gpubox", Online: true, Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Features: []string{"linux"}}
	machines := []model.Machine{spare, gpubox}

	fromHere := model.Job{PinMachine: "spare", Needs: model.Needs{Cores: 1, MemMB: 512}}
	fromLaptop := fromHere
	fromLaptop.Submitter = "laptop"
	for _, j := range []*model.Job{&fromHere, &fromLaptop} {
		if err := placeByNeeds(j, "workstation"); err != nil {
			t.Fatal(err)
		}
	}
	if err := refusePin(machines, fromHere); err != nil {
		t.Fatalf("from the coordinator's machine: %v", err)
	}
	if !sched.MachineFitsNow(spare, sched.Usage{}, fromHere, fromHere.Needs, now) {
		t.Fatalf("a pinned job from the coordinator's machine doesn't fit the machine not used: %s", sched.Refuse(spare, sched.Usage{}, fromHere, fromHere.Needs, now))
	}
	if sched.MachineFitsStatic(gpubox, fromHere, fromHere.Needs, now) {
		t.Fatal("a job pinned to spare fits gpubox")
	}
	err := refusePin(machines, fromLaptop)
	if err == nil || !strings.Contains(err.Error(), "spare has jobs off") || !strings.Contains(err.Error(), "only from the coordinator's machine") || !strings.Contains(err.Error(), "takt machine set spare --jobs on") {
		t.Fatalf("from another machine: %v", err)
	}
	if sched.MachineFitsStatic(spare, fromLaptop, fromLaptop.Needs, now) {
		t.Fatal("a machine not used took a pinned job from another machine")
	}
	// A fleet job never goes to a machine not used.
	fleet := model.Job{Needs: model.Needs{Cores: 1, MemMB: 512}}
	if sched.MachineFitsStatic(spare, fleet, fleet.Needs, now) {
		t.Fatal("a fleet job fits a machine not used")
	}
	if err := refusePin(machines, model.Job{PinMachine: "nowhere"}); err == nil || !strings.Contains(err.Error(), `no machine named "nowhere"`) {
		t.Fatalf("unknown machine: %v", err)
	}
	if err := placeByNeeds(&model.Job{Here: true, PinMachine: "spare"}, "workstation"); err == nil || !strings.Contains(err.Error(), "runs here on workstation") || !strings.Contains(err.Error(), "can't go to spare") {
		t.Fatalf("a job that runs here, sent elsewhere: %v", err)
	}
	if here := (model.Job{Here: true, PinMachine: "workstation"}); placeByNeeds(&here, "workstation") != nil || here.PinMachine != "" {
		t.Fatalf("a job that runs here, sent here: %+v", here)
	}
	if got := describeNeeds([]string{"on:spare"}, false); got != "sent to spare with --machine" {
		t.Fatalf("%q", got)
	}
}

// End to end: a pinned job from the coordinator's socket runs on the
// machine not used, and a fleet job submitted with it still waits.
func TestAPinnedJobRunsOnTheMachineNotUsed(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.probeFn = idleProbe
	serveLink(t, c)
	_, tok, err := c.joinLine(JoinOptions{NotUsed: true})
	if err != nil {
		t.Fatal(err)
	}
	joinWith(t, c, "spare", tok)
	c.StartLoops()

	pinned, err := c.Submit(model.Job{Command: "echo pinned", Kind: "test spare", Detached: true, PinMachine: "spare", Needs: model.Needs{Cores: 1, MemMB: 256}})
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := c.Submit(model.Job{Command: "echo fleet", Kind: "fleet", Detached: true, Needs: model.Needs{Cores: 1, MemMB: 256}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, pinned.ID)
	if err != nil || done.State != model.StateDone || done.Machine != "spare" {
		t.Fatalf("pinned job: %+v %v", done, err)
	}
	if j, _, _ := c.store.GetJob(fleet.ID); j.State != model.StateQueued {
		t.Fatalf("a fleet job ran on the machine not used: %+v", j)
	}
}
