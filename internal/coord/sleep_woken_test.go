package coord

import (
	"context"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

func macMini(now time.Time) model.Machine {
	return model.Machine{Name: "mac-mini", OS: "linux", Online: true, Cores: 10, MemTotalMB: 16000, MemAvailMB: 14000,
		Features: []string{"linux"}, Power: ready(), AutoSleep: true, LastProbeAt: now}
}

// A deploy canary woke mac-mini, asleep for half an hour, and auto-sleep put
// it back to sleep two minutes later: the time it slept counted as idle,
// and the canary listed it "not tested".
func TestAMachineThatWokeStartsItsIdleTimeAfresh(t *testing.T) {
	c, slept, _ := powerCoord(t)
	now := time.Now()
	mini := macMini(now)
	c.mu.Lock()
	c.lastBusy = map[string]time.Time{"mac-mini": now.Add(-AutoSleepAfter - 30*time.Minute)} // asleep since
	c.noteConnectedLocked("mac-mini", true, now)
	c.powerTickLocked([]model.Machine{mini}, nil, nil, nil, now.Add(time.Second))
	c.powerTickLocked([]model.Machine{mini}, nil, nil, nil, now.Add(3*time.Minute))
	c.mu.Unlock()
	if n := got(slept); n != "" {
		t.Fatalf("%s went back to sleep minutes after it woke", n)
	}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{mini}, nil, nil, nil, now.Add(AutoSleepAfter+time.Minute))
	c.mu.Unlock()
	if got(slept) != "mac-mini" {
		t.Fatal("idle for AutoSleepAfter after it woke, it didn't sleep")
	}
}

func TestAMachineThatJustConnectedWaitsForAPassWithItsFreshProbe(t *testing.T) {
	c, slept, _ := powerCoord(t)
	now := time.Now()
	mini := macMini(now.Add(-time.Hour)) // its last probe is from before it connected
	c.mu.Lock()
	c.lastBusy = map[string]time.Time{"mac-mini": now.Add(-2 * AutoSleepAfter)}
	c.noteConnectedLocked("mac-mini", false, now) // not a wake: idle time is kept
	c.powerTickLocked([]model.Machine{mini}, nil, nil, nil, now.Add(time.Second))
	mini.LastProbeAt = now.Add(2 * time.Second)
	c.powerTickLocked([]model.Machine{mini}, nil, nil, nil, now.Add(3*time.Second)) // plans with the fresh probe
	c.mu.Unlock()
	if n := got(slept); n != "" {
		t.Fatalf("%s slept before a scheduling pass saw its fresh probe", n)
	}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{mini}, nil, nil, nil, now.Add(4*time.Second))
	c.mu.Unlock()
	if got(slept) != "mac-mini" {
		t.Fatal("idle, after a pass with its fresh probe, it didn't sleep")
	}
}

func TestAQueuedJobPinnedToAMachineKeepsItAwake(t *testing.T) {
	c, slept, _ := powerCoord(t)
	now := time.Now()
	mini := macMini(now)
	// It can't run the job as it is (no xcode yet), but nothing else can.
	pinned := model.Job{ID: "canary", PinMachine: "mac-mini", Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"on:mac-mini", "xcode"}}}
	c.mu.Lock()
	c.lastBusy = map[string]time.Time{"mac-mini": now.Add(-2 * AutoSleepAfter)}
	c.powerTickLocked([]model.Machine{mini}, nil, []model.Job{pinned}, nil, now)
	c.mu.Unlock()
	if n := got(slept); n != "" {
		t.Fatalf("%s slept with a job pinned to it queued", n)
	}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{mini}, nil, nil, nil, now.Add(time.Second))
	c.mu.Unlock()
	if got(slept) != "mac-mini" {
		t.Fatal("with the pinned job gone, the idle machine didn't sleep")
	}
}

func TestAMachineWokenForAJobStaysAwakeUntilTheJobLeavesTheQueue(t *testing.T) {
	c, slept, woke := powerCoord(t)
	now := time.Now()
	mini := macMini(now)
	mini.Online, mini.AsleepSince = false, now.Add(-time.Hour)
	job := model.Job{ID: "j", Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"linux"}}}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{mini}, nil, []model.Job{job}, nil, now)
	c.mu.Unlock()
	if got(woke) != "mac-mini" {
		t.Fatal("queued work didn't wake it")
	}
	// Awake, its fresh probe shows less memory free for jobs than the job
	// asks: it can't take it as it is, yet the job is what it was woken for.
	mini.Online, mini.AsleepSince, mini.MemTotalMB = true, time.Time{}, 1024
	c.mu.Lock()
	c.lastBusy["mac-mini"] = now.Add(-2 * AutoSleepAfter)
	c.powerTickLocked([]model.Machine{mini}, nil, []model.Job{job}, nil, now.Add(time.Minute))
	c.mu.Unlock()
	if n := got(slept); n != "" {
		t.Fatalf("%s slept while the job it was woken for was still queued", n)
	}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{mini}, nil, nil, nil, now.Add(2*time.Minute)) // placed elsewhere
	c.mu.Unlock()
	if got(slept) != "mac-mini" {
		t.Fatal("once the job left the queue, the idle machine didn't sleep")
	}
}

func TestStartedJobsKeepTheirMachineBusyInTheSameTick(t *testing.T) {
	c, slept, _ := powerCoord(t)
	now := time.Now()
	mini := macMini(now)
	_ = c.store.UpsertMachine(mini)
	c.mu.Lock()
	c.lastBusy = map[string]time.Time{"mac-mini": now.Add(-2 * AutoSleepAfter)}
	c.mu.Unlock()
	job := model.Job{ID: "starts", State: model.StateQueued, Detached: true, CreatedAt: now, Command: "true",
		Needs: model.Needs{Cores: 1, MemMB: 256, Features: []string{"linux"}}, LogPath: t.TempDir() + "/starts.log"}
	if err := c.store.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	c.scheduleTick()
	if j, _, _ := c.store.GetJob("starts"); j.Machine != "mac-mini" {
		t.Fatalf("the job didn't start on mac-mini: %s on %q", j.State, j.Machine)
	}
	if n := got(slept); n != "" {
		t.Fatalf("%s was put to sleep in the tick that started a job there", n)
	}
}

// zenbook-windows ignores Wake-on-LAN in Modern Standby: Takt sent it a
// packet every minute and its job read "waking zenbook-windows" for good.
func TestAMachineThatMissesThreeWakesIsNoLongerWoken(t *testing.T) {
	c, _, woke := powerCoord(t)
	now := time.Now()
	zen := model.Machine{Name: "zenbook-windows", OS: "windows", Cores: 16, MemTotalMB: 32000,
		Features: []string{"windows", "zen-only"}, Power: ready(), AutoSleep: true, AsleepSince: now.Add(-time.Hour)}
	if err := c.store.UpsertMachine(zen); err != nil {
		t.Fatal(err)
	}
	for range model.MaxWakeTries + 1 {
		c.noteWakeFailed("zenbook-windows")
	}
	zen, _, _ = c.store.GetMachine("zenbook-windows")
	if !zen.WontWake() || zen.WakeFailures != model.MaxWakeTries {
		t.Fatalf("after %d missed wakes: %d failures", model.MaxWakeTries+1, zen.WakeFailures)
	}
	const want = "can't be woken by Wake-on-LAN (it didn't come back after 3 tries)"
	if _, err := c.Wake(context.Background(), "zenbook-windows"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Wake: %v", err)
	}
	if sched.WakeableForWork(zen) {
		t.Fatal("the scheduler still holds jobs for it")
	}

	job := model.Job{ID: "j", Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"zen-only"}}}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{zen}, nil, []model.Job{job}, nil, now)
	c.mu.Unlock()
	if n := got(woke); n != "" {
		t.Fatalf("%s was sent another wake packet", n)
	}

	ms := []model.MachineStatus{{Machine: zen}, {Machine: model.Machine{Name: "chalk", Online: true, Cores: 24, MemTotalMB: 60000, Features: []string{"linux"}}}}
	if why := explainWaitReason(job, ms, nil, "", nil, false, now); !strings.Contains(why, "waits for zenbook-windows: "+want) {
		t.Fatalf("a job only it can run: %q", why)
	}
	pinned := model.Job{ID: "p", PinMachine: "zenbook-windows", Needs: model.Needs{Cores: 1, MemMB: 512, Features: []string{"on:zenbook-windows"}}}
	if why := explainWaitReason(pinned, ms, nil, "", nil, false, now); !strings.Contains(why, want) || strings.Contains(why, "waking") {
		t.Fatalf("a job pinned to it: %q", why)
	}

	// It connects by itself: Takt wakes it for work again.
	c.linkConnected("zenbook-windows", link.Hello{Machine: "zenbook-windows", OS: "windows", Arch: "amd64"})
	zen, _, _ = c.store.GetMachine("zenbook-windows")
	if zen.WakeFailures != 0 {
		t.Fatalf("after it connected: %d failures", zen.WakeFailures)
	}
}
