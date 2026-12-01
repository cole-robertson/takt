package coord

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
	"takt.now/takt/internal/sched"
)

// Takt can put a machine to sleep and wake it with a magic packet, when the
// machine reports it can be woken (power.Info). With auto-sleep on, a machine
// that has been idle for AutoSleepAfter with nothing queued it could run goes
// to sleep, and a queued job no awake machine can take wakes it.

const (
	// AutoSleepAfter is how long a machine with auto-sleep on stays idle first.
	AutoSleepAfter = 30 * time.Minute
	// WakeTimeout is how long Wake waits for the worker to dial back in.
	WakeTimeout = 3 * time.Minute
	// rewakeAfter keeps auto-wake from sending packets every tick. Short: a
	// packet that reaches a machine still going to sleep is lost, and a job
	// then waited five minutes for the next one.
	rewakeAfter = time.Minute
	// wakeRetryAfter is how long a machine that missed its wake deadline
	// stays given up on: jobs overcommit an awake machine instead of waiting
	// for it, until a later wake gets its own deadline.
	wakeRetryAfter = 30 * time.Minute
)

// wakeGaveUpLocked names the machines Takt has been waking for work longer
// than WakeTimeout: jobs held for them stop waiting and overcommit instead.
func (c *Coordinator) wakeGaveUpLocked(now time.Time) map[string]bool {
	out := map[string]bool{}
	for name, since := range c.wakeSince {
		if now.Sub(since) >= WakeTimeout {
			out[name] = true
		}
	}
	return out
}

// Sleep puts a machine to sleep now.
func (c *Coordinator) Sleep(name string) error {
	m, ok, err := c.store.GetMachine(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no machine named %q", name)
	}
	if name == "local" || m.SSHHost == "local" {
		return errors.New("the coordinator's own machine never sleeps: every other machine needs it")
	}
	if m.Asleep() {
		return fmt.Errorf("%s is already asleep (since %s)", name, m.AsleepSince.Local().Format("15:04"))
	}
	if m.Power != nil && m.Power.SleepsItself {
		return fmt.Errorf("%s sleeps by Windows' own timer after %d idle minutes; no program can put it to sleep on demand", name, m.Power.IdleSleepMin)
	}
	if !m.Online || !m.Link || !c.hub.Connected(name) {
		return fmt.Errorf("%s isn't connected, so Takt can't put it to sleep", name)
	}
	if !m.Power.Ready() {
		return fmt.Errorf("Takt won't put %s to sleep: %s", name, m.Power.WhyNot())
	}
	if n := c.runningOn(name); n > 0 {
		return fmt.Errorf("%s is running %d job(s); it sleeps once they finish", name, n)
	}
	m.AsleepSince = time.Now()
	if err := c.store.UpsertMachine(m); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var stderr strings.Builder
	code, err := c.hub.Exec(ctx, name, []string{"sleep"}, nil, nil, &stderr)
	if err != nil || code != 0 {
		m.AsleepSince = time.Time{}
		_ = c.store.UpsertMachine(m)
		if err == nil {
			err = errors.New(strings.TrimSpace(stderr.String()))
		}
		return fmt.Errorf("%s didn't go to sleep: %v", name, err)
	}
	fmt.Fprintf(os.Stderr, "takt: put %s to sleep\n", name)
	c.triggerTick()
	return nil
}

// NotAsleepAfter is how long a machine Takt put to sleep may go on
// answering before Takt decides it never slept: a sleeping machine's link
// drops within seconds.
var NotAsleepAfter = 2 * time.Minute

// stillAwake undoes the sleep of a machine whose worker still answers
// NotAsleepAfter after Takt put it to sleep, so it takes jobs again, and
// logs why with what its worker saw of the attempt.
func (c *Coordinator) stillAwake(m *model.Machine, now time.Time) {
	if !m.Asleep() || now.Sub(m.AsleepSince) < NotAsleepAfter {
		return
	}
	attempt := m.LastSleep
	if attempt != nil && attempt.At.Before(m.AsleepSince.Add(-time.Minute)) {
		attempt = nil // an older attempt's
	}
	why := attempt.Describe()
	fmt.Fprintf(os.Stderr, "takt: %s didn't go to sleep (%s)\n", m.Name, why)
	m.AsleepSince = time.Time{}
	_, _ = c.addEvent(m.Name, WorkerEvent{Kind: "sleep", Text: fmt.Sprintf("%s didn't go to sleep (%s); it takes jobs again", m.Name, why)})
}

// Wake sends a machine the magic packet and waits for its worker to dial back in.
// wakeSender picks who sends a machine's wake packet: the coordinator when
// the sleeper is on its network ("" means the coordinator), else an awake
// joined machine on the sleeper's network, since a magic packet is a LAN
// broadcast. With none there, nobody can wake it.
func wakeSender(target model.Machine, coordBroadcast string, machines []model.Machine, connected func(string) bool) (string, error) {
	if target.Power == nil || target.Power.Broadcast == "" || coordBroadcast == "" || target.Power.Broadcast == coordBroadcast {
		return "", nil
	}
	for _, m := range machines {
		if m.Name == target.Name || !m.Link || m.Asleep() || m.Power == nil || m.Power.Broadcast != target.Power.Broadcast {
			continue
		}
		if connected(m.Name) {
			return m.Name, nil
		}
	}
	return "", fmt.Errorf("%s is on another network (%s) and no awake machine there can send its wake packet; wake it by hand or keep one machine on that network awake", target.Name, target.Power.Broadcast)
}

func (c *Coordinator) Wake(ctx context.Context, name string) (time.Duration, error) {
	m, ok, err := c.store.GetMachine(name)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("no machine named %q", name)
	}
	if c.hub.Connected(name) && !m.Asleep() {
		return 0, nil // already awake
	}
	if m.Power != nil && !m.Power.Wakeable {
		return 0, fmt.Errorf("%s can't be woken over the network: %s. Fix: %s", name, m.Power.Reason, m.Power.Fix)
	}
	if m.Power == nil || m.Power.MAC == "" {
		return 0, fmt.Errorf("%s never reported a network address to wake it at", name)
	}
	start := time.Now()
	c.mu.Lock()
	if c.wokeAt == nil {
		c.wokeAt = map[string]time.Time{}
	}
	c.wokeAt[name] = start
	c.mu.Unlock()
	all, _ := c.store.ListMachines()
	coordBroadcast := ""
	for _, x := range all {
		if (x.Name == "local" || x.SSHHost == "local") && x.Power != nil {
			coordBroadcast = x.Power.Broadcast
		}
	}
	relay, err := wakeSender(m, coordBroadcast, all, c.hub.Connected)
	if err != nil {
		return 0, err
	}
	send := func() error { return power.Wake(m.Power.MAC, m.Power.Broadcast, "255.255.255.255") }
	if relay != "" {
		// A magic packet doesn't cross routers or Tailscale: a machine on
		// the sleeper's own network sends it.
		send = func() error {
			var stderr strings.Builder
			code, err := c.hub.Exec(ctx, relay, []string{"send-wake", m.Power.MAC, m.Power.Broadcast}, nil, nil, &stderr)
			if err == nil && code != 0 {
				err = fmt.Errorf("%s couldn't send it: %s", relay, strings.TrimSpace(stderr.String()))
			}
			return err
		}
		fmt.Fprintf(os.Stderr, "takt: %s sends the wake packet for %s from its network\n", relay, name)
	}
	if err := send(); err != nil {
		return 0, fmt.Errorf("sending the wake packet: %w", err)
	}
	fmt.Fprintf(os.Stderr, "takt: waking %s (%s)\n", name, m.Power.MAC)
	deadline := time.Now().Add(WakeTimeout)
	resend := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if c.hub.Connected(name) {
			return time.Since(start), nil
		}
		if time.Now().After(resend) {
			_ = send() // a packet can be lost; a sleeping machine never answers
			resend = time.Now().Add(15 * time.Second)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return 0, fmt.Errorf("%s didn't come back within %s after the wake packet", name, WakeTimeout)
}

// SetAutoSleep turns auto-sleep on or off for a machine.
func (c *Coordinator) SetAutoSleep(name string, on bool) error {
	return c.SetAutoSleepFrom(name, on, "")
}

// SetAutoSleepFrom is SetAutoSleep that logs who asked ("the dashboard",
// "the CLI", ...): a machine whose sleep must stay off had it turned back on
// twice, and nothing said by what.
func (c *Coordinator) SetAutoSleepFrom(name string, on bool, from string) error {
	m, ok, err := c.store.GetMachine(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no machine named %q", name)
	}
	if on && (name == "local" || m.SSHHost == "local") {
		return errors.New("the coordinator's own machine never sleeps")
	}
	if on && !m.Power.Ready() {
		return fmt.Errorf("Takt can't sleep and wake %s yet: %s", name, m.Power.WhyNot())
	}
	if m.AutoSleep != on {
		state := "off"
		if on {
			state = "on"
		}
		if from == "" {
			from = "an API call"
		}
		fmt.Fprintf(os.Stderr, "takt: auto-sleep %s for %s, from %s\n", state, name, from)
	}
	m.AutoSleep = on
	return c.store.UpsertMachine(m)
}

func (c *Coordinator) runningOn(name string) int {
	running, _ := c.store.ListJobsByStates(model.StateRunning)
	n := 0
	for _, j := range running {
		if j.Machine == name {
			n++
		}
	}
	return n
}

// powerTick runs from each scheduling tick: it notes which machines are busy,
// wakes asleep machines that queued work needs, and puts idle auto-sleep
// machines to sleep. It never blocks the tick.
func (c *Coordinator) powerTickLocked(machines []model.Machine, running, unplaced []model.Job, history map[string]model.HistoryStats, now time.Time) {
	if c.lastBusy == nil {
		c.lastBusy = map[string]time.Time{}
	}
	busy := map[string]bool{}
	for _, j := range running {
		busy[j.Machine] = true
		c.lastBusy[j.Machine] = now
	}
	if c.wakeSince == nil {
		c.wakeSince = map[string]time.Time{}
	}
	for _, m := range machines {
		if _, ok := c.lastBusy[m.Name]; !ok {
			c.lastBusy[m.Name] = now // idle time counts from when the coordinator first saw it
		}
		if since, ok := c.wakeSince[m.Name]; ok && ((m.Online && !m.Asleep()) || now.Sub(since) >= wakeRetryAfter) {
			delete(c.wakeSince, m.Name) // it came back, or a later wake gets a fresh deadline
		}
	}
	// Wake: a queued job no awake machine took this tick, that an asleep one could run.
	// An auto-sleep machine that dropped off on its own (a Mac that went back
	// to sleep after a network wake) counts too: it is most likely asleep.
	for _, m := range machines {
		dozed := !m.Online && m.AutoSleep && !m.WaitingForLogin()
		if !(m.Asleep() || dozed) || m.Power == nil || !m.Power.Wakeable || m.Paused() {
			continue
		}
		if t, ok := c.wokeAt[m.Name]; ok && now.Sub(t) < rewakeAfter {
			continue
		}
		awake := m
		awake.Online, awake.AsleepSince = true, time.Time{}
		for _, j := range unplaced {
			if sched.MachineFitsStatic(awake, j, sched.EffectiveNeeds(j, history), now) {
				name := m.Name
				if c.wokeAt == nil {
					c.wokeAt = map[string]time.Time{}
				}
				c.wokeAt[name] = now
				if _, ok := c.wakeSince[name]; !ok {
					c.wakeSince[name] = now
				}
				fmt.Fprintf(os.Stderr, "takt: waking %s for queued job %s\n", name, j.ID)
				wake := c.Wake
				if c.wakeFn != nil {
					wake = c.wakeFn
				}
				go func() {
					if _, err := wake(context.Background(), name); err != nil {
						fmt.Fprintf(os.Stderr, "takt: %v\n", err)
						// Jobs held for it stop waiting now, not at the deadline.
						c.mu.Lock()
						c.wakeSince[name] = time.Now().Add(-WakeTimeout)
						c.mu.Unlock()
						c.triggerTick()
					}
				}()
				break
			}
		}
	}
	// Sleep: auto-sleep machines idle long enough with nothing queued they could run.
	for _, m := range machines {
		if !m.AutoSleep || m.Paused() || m.Asleep() || !m.Online || busy[m.Name] || !m.Power.Ready() || m.Name == "local" {
			continue
		}
		if m.Power.SleepsItself || now.Sub(c.lastBusy[m.Name]) < AutoSleepAfter {
			continue // one that sleeps by its own timer goes when idle, by itself
		}
		wanted := false
		for _, j := range unplaced {
			if sched.MachineFitsStatic(m, j, sched.EffectiveNeeds(j, history), now) {
				wanted = true
				break
			}
		}
		if wanted {
			continue
		}
		name := m.Name
		c.lastBusy[name] = now // one attempt per idle period
		sleep := c.Sleep
		if c.sleepFn != nil {
			sleep = c.sleepFn
		}
		go func() {
			if err := sleep(name); err != nil {
				fmt.Fprintf(os.Stderr, "takt: auto-sleep: %v\n", err)
			}
		}()
	}
}
