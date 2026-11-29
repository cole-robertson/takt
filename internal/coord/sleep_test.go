package coord

import (
	"context"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
)

func ready() *power.Info {
	return &power.Info{Wakeable: true, CanSuspend: true, MAC: "30:c5:99:a8:ed:44", Broadcast: "192.168.8.255"}
}

func powerCoord(t *testing.T) (*Coordinator, chan string, chan string) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	slept, woke := make(chan string, 4), make(chan string, 4)
	c.sleepFn = func(n string) error { slept <- n; return nil }
	c.wakeFn = func(_ context.Context, n string) (time.Duration, error) { woke <- n; return 0, nil }
	return c, slept, woke
}

func got(ch chan string) string {
	select {
	case n := <-ch:
		return n
	case <-time.After(time.Second):
		return ""
	}
}

func TestAnIdleAutoSleepMachineSleepsAndQueuedWorkWakesIt(t *testing.T) {
	c, slept, woke := powerCoord(t)
	now := time.Now()
	flow := model.Machine{Name: "flow", OS: "linux", Link: true, Online: true, Cores: 12, MemTotalMB: 31000, MemAvailMB: 28000,
		Features: []string{"linux"}, Power: ready(), AutoSleep: true}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{flow}, nil, nil, nil, now) // first sight: idle counts from now
	c.lastBusy["flow"] = now.Add(-AutoSleepAfter - time.Minute)
	c.powerTickLocked([]model.Machine{flow}, nil, nil, nil, now)
	c.mu.Unlock()
	if got(slept) != "flow" {
		t.Fatal("an idle auto-sleep machine didn't sleep")
	}

	// Asleep, and a job only it could run is queued: it's woken, once.
	flow.Online, flow.AsleepSince = false, now
	job := model.Job{ID: "j", Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"linux"}}}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{flow}, nil, []model.Job{job}, nil, now)
	c.powerTickLocked([]model.Machine{flow}, nil, []model.Job{job}, nil, now.Add(time.Second))
	c.mu.Unlock()
	if got(woke) != "flow" || got(woke) != "" {
		t.Fatal("queued work didn't wake it exactly once")
	}
}

func TestMachinesThatMustStayAwakeDont(t *testing.T) {
	c, slept, _ := powerCoord(t)
	now := time.Now()
	long := now.Add(-2 * AutoSleepAfter)
	busy := model.Machine{Name: "busy", Link: true, Online: true, Power: ready(), AutoSleep: true}
	off := model.Machine{Name: "off", Link: true, Online: true, Power: ready()} // auto-sleep not on
	unwakeable := model.Machine{Name: "mac", Link: true, Online: true, AutoSleep: true,
		Power: &power.Info{CanSuspend: true, Reason: "USB adapter", Fix: "built-in port"}}
	wanted := model.Machine{Name: "wanted", OS: "linux", Link: true, Online: true, Cores: 8, MemTotalMB: 16000, MemAvailMB: 15000,
		Features: []string{"linux"}, Power: ready(), AutoSleep: true}
	c.mu.Lock()
	c.lastBusy = map[string]time.Time{"busy": long, "off": long, "mac": long, "wanted": long}
	c.powerTickLocked([]model.Machine{busy, off, unwakeable, wanted},
		[]model.Job{{ID: "r", Machine: "busy"}},
		[]model.Job{{ID: "q", Needs: model.Needs{Cores: 1, MemMB: 512, Features: []string{"linux"}}}}, nil, now)
	c.mu.Unlock()
	if n := got(slept); n != "" {
		t.Fatalf("%s went to sleep", n)
	}
}

func TestSleepRefusesWithTheFix(t *testing.T) {
	c, _, _ := powerCoord(t)
	_ = c.store.UpsertMachine(model.Machine{Name: "mac-mini", Link: true, Online: true,
		Power: &power.Info{CanSuspend: true, Reason: "it reaches the LAN through USB 10/100/1G/2.5G LAN", Fix: "plug the network cable into the Mac's built-in Ethernet port (en0)"}})
	if err := c.Sleep("mac-mini"); err == nil || !strings.Contains(err.Error(), "isn't connected") {
		t.Fatalf("not connected: %v", err) // no link in this test
	}
	err := c.Sleep("local")
	if err == nil || !strings.Contains(err.Error(), "never sleeps") {
		t.Fatalf("local: %v", err)
	}
	if err := c.SetAutoSleep("mac-mini", true); err == nil || !strings.Contains(err.Error(), "built-in Ethernet port") {
		t.Fatalf("auto-sleep on an unwakeable Mac: %v", err)
	}
	if _, err := c.Wake(context.Background(), "mac-mini"); err == nil || !strings.Contains(err.Error(), "USB") {
		t.Fatalf("wake an unwakeable Mac: %v", err)
	}
}
