package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

func TestCommandPowerPermissionsAndPrivacy(t *testing.T) {
	c, _, _ := powerCoord(t)
	m := model.Machine{Name: "burst", OS: "linux"}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		remote, denied bool
		want           int
	}{{true, false, 403}, {false, true, 403}, {false, false, 200}} {
		mux := http.NewServeMux()
		c.addRoutes(mux, test.remote)
		r := httptest.NewRequest("POST", "/machines/burst/power-commands", strings.NewReader(`{"wake":"synthetic-start","sleep":"synthetic-stop"}`))
		if test.denied {
			r = r.WithContext(context.WithValue(r.Context(), powerAdminKey{}, false))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != test.want {
			t.Fatalf("%+v: %s", test, w.Body)
		}
	}
	cur, _, err := c.store.GetMachine(m.Name)
	if err != nil || !cur.CommandPower || !cur.AutoSleep {
		t.Fatalf("missing power policy %+v %v", cur, err)
	}
	if err := c.store.UpsertMachine(cur); err != nil {
		t.Fatal(err)
	}
	up, down, err := c.store.PowerCommands(m.Name)
	if err != nil || up != "synthetic-start" || down != "synthetic-stop" {
		t.Fatalf("probe dropped commands: %v", err)
	}
	st, err := c.Status()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "synthetic-") {
		t.Fatal("command visible in status")
	}
	if err := c.setPowerCommands(m.Name, powerCommands{Wake: "only"}); err == nil {
		t.Fatal("accepted incomplete pair")
	}
	if err := c.setPowerCommands(m.Name, powerCommands{}); err != nil {
		t.Fatal(err)
	}
	cur, _, _ = c.store.GetMachine(m.Name)
	if cur.CommandPower || cur.AutoSleep {
		t.Fatal("failed to clear power policy")
	}
}

func TestCommandPowerWakesOnceAndSleepsJoinedWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell fixtures")
	}
	c, _, _ := powerCoord(t)
	serveLink(t, c)
	_, token, err := c.joinLine(JoinOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.probeFn = idleProbe
	m := model.Machine{Name: "burst", OS: "linux", Cores: 8, MemTotalMB: 16000, MemAvailMB: 15000}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "commands")
	pair := powerCommands{fmt.Sprintf("echo start:$TAKT_MACHINE >> %q", log), fmt.Sprintf("echo stop:$TAKT_MACHINE >> %q", log)}
	if err := c.setPowerCommands(m.Name, pair); err != nil {
		t.Fatal(err)
	}
	c.sleepFn = nil
	c.wakeFn = nil
	j, err := c.Submit(model.Job{Command: "echo ok", Detached: true, Needs: model.Needs{Cores: 1, MemMB: 256}})
	if err != nil {
		t.Fatal(err)
	}
	c.scheduleTick()
	c.scheduleTick()
	waitFor(t, "overflow start", 5*time.Second, func() bool { b, _ := os.ReadFile(log); return string(b) == "start:burst\n" })
	if _, err := c.Wake(context.Background(), m.Name); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("concurrent wake: %v", err)
	}
	joinWith(t, c, m.Name, token)
	waitFor(t, "wake completion", 5*time.Second, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return !c.powerBusy[m.Name] })
	waitFor(t, "online", 5*time.Second, func() bool { cur, _, _ := c.store.GetMachine(m.Name); return cur.Online })
	if err := c.Cancel(j.ID, "finished fixture"); err != nil {
		t.Fatal(err)
	}
	if err := c.Sleep(m.Name); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(log); string(b) != "start:burst\nstop:burst\n" {
		t.Fatalf("power calls %q", b)
	}
}

func TestMaxAwakeDrainsAndSleepsOverflowWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell fixtures")
	}
	c, _, _ := powerCoord(t)
	serveLink(t, c)
	_, token, err := c.joinLine(JoinOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.probeFn = idleProbe
	m := model.Machine{Name: "burst", OS: "linux", Cores: 8, MemTotalMB: 16000, MemAvailMB: 15000}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "commands")
	if err := c.setPowerCommands(m.Name, powerCommands{
		Wake:  fmt.Sprintf("echo start >> %q", log),
		Sleep: fmt.Sprintf("echo stop >> %q", log),
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetMaxAwake(m.Name, 5*time.Minute, "test"); err == nil {
		t.Fatal("accepted max-awake below 10m")
	}
	if err := c.SetMaxAwake(m.Name, 10*time.Minute, "test"); err != nil {
		t.Fatal(err)
	}
	c.sleepFn = nil
	c.wakeFn = nil
	joinWith(t, c, m.Name, token)
	waitFor(t, "online", 5*time.Second, func() bool { cur, _, _ := c.store.GetMachine(m.Name); return cur.Online })

	// Simulate an active running job and a queued job when max-awake expires.
	// The pre-plan pass must mark the worker draining before sched.Plan places
	// the queued job onto it.
	runningJob := model.Job{ID: "job-1", Command: "sleep 60", State: model.StateRunning, Machine: m.Name, StartedAt: time.Now(), Detached: true}
	if err := c.store.SaveJob(runningJob); err != nil {
		t.Fatal(err)
	}
	queuedJob := model.Job{ID: "job-2", Command: "echo hi", State: model.StateQueued, Detached: true, Needs: model.Needs{Cores: 1, MemMB: 512}}
	if err := c.store.SaveJob(queuedJob); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := c.store.GetMachine(m.Name)
	expiredAwake := time.Now().Add(-11 * time.Minute)
	cur.AwakeSince = expiredAwake
	if err := c.store.UpsertMachine(cur); err != nil {
		t.Fatal(err)
	}
	// A transport reconnect while awake must preserve AwakeSince.
	c.linkConnected(m.Name, link.Hello{OS: "linux", Arch: "amd64", Version: "test"})
	cur, _, _ = c.store.GetMachine(m.Name)
	if !cur.AwakeSince.Equal(expiredAwake) {
		t.Fatalf("reconnect reset AwakeSince: got %v, want %v", cur.AwakeSince, expiredAwake)
	}

	c.scheduleTick()
	cur, _, _ = c.store.GetMachine(m.Name)
	if !cur.Draining() || !cur.SleepWhenDrained {
		t.Fatalf("expected draining with sleep_when_drained, got %+v", cur)
	}
	if j2, _, _ := c.store.GetJob(queuedJob.ID); j2.Machine == m.Name {
		t.Fatalf("queued job was placed on expired worker before drain took effect: %+v", j2)
	}
	if cur.Asleep() {
		t.Fatal("slept while a job was still running")
	}
	if b, _ := os.ReadFile(log); len(b) != 0 {
		t.Fatalf("sleep command ran while job was still active: %q", b)
	}
	queuedJob.State = model.StateCancelled
	if err := c.store.SaveJob(queuedJob); err != nil {
		t.Fatal(err)
	}

	// Once the running job ends, the next tick sleeps the worker and clears
	// drain and AwakeSince.
	runningJob.State = model.StateDone
	if err := c.store.SaveJob(runningJob); err != nil {
		t.Fatal(err)
	}
	c.scheduleTick()
	waitFor(t, "max-awake sleep", 5*time.Second, func() bool {
		b, _ := os.ReadFile(log)
		return strings.Contains(string(b), "stop\n")
	})
	waitFor(t, "drain cleared after sleep", 5*time.Second, func() bool {
		cur, _, _ := c.store.GetMachine(m.Name)
		return cur.Asleep() && !cur.Draining() && !cur.SleepWhenDrained && cur.AwakeSince.IsZero()
	})

	// Simulate a failed post-sleep drain cleanup write: the next tick must
	// clear the stale drain flags on the asleep machine so it can wake again.
	cur, _, _ = c.store.GetMachine(m.Name)
	cur.DrainingSince = time.Now().Add(-time.Minute)
	cur.SleepWhenDrained = true
	if err := c.store.SetAdmission(cur); err != nil {
		t.Fatal(err)
	}
	c.scheduleTick()
	cur, _, _ = c.store.GetMachine(m.Name)
	if cur.Draining() || cur.SleepWhenDrained {
		t.Fatalf("tick did not recover stale sleep drain on asleep worker: %+v", cur)
	}

	// Clear max-awake.
	if err := c.SetMaxAwake(m.Name, 0, "test"); err != nil {
		t.Fatal(err)
	}
	cur, _, _ = c.store.GetMachine(m.Name)
	if cur.MaxAwakeSec != 0 {
		t.Fatalf("failed to clear max-awake: %d", cur.MaxAwakeSec)
	}
}

func TestMaxAwakeDrainOutlastsAFailedSleepAndEndsWithItsLimit(t *testing.T) {
	c, _, _ := powerCoord(t)
	now := time.Now()
	drained := model.Machine{Name: "burst", OS: "linux", Online: true, Cores: 4, MemTotalMB: 8192, MemAvailMB: 7000,
		CommandPower: true, AutoSleep: true, MaxAwakeSec: 600, AwakeSince: now.Add(-time.Hour)}
	if err := c.store.UpsertMachine(drained); err != nil {
		t.Fatal(err)
	}
	prepare := func() model.Machine {
		t.Helper()
		ms, err := c.store.ListMachines()
		if err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		c.prepareMaxAwakeLocked(ms, now)
		c.mu.Unlock()
		cur, _, _ := c.store.GetMachine("burst")
		return cur
	}
	if m := prepare(); !m.SleepWhenDrained {
		t.Fatal("an expired machine wasn't drained")
	}

	// While its sleep command runs it is marked asleep already. The command
	// may fail, so a tick in between leaves the drain and its age alone.
	if err := c.reservePower("burst"); err != nil {
		t.Fatal(err)
	}
	if err := c.setAsleepSince("burst", now); err != nil {
		t.Fatal(err)
	}
	if m := prepare(); !m.Draining() || !m.SleepWhenDrained || m.AwakeSince.IsZero() {
		t.Errorf("a tick during the sleep command ended the drain: %+v", m)
	}
	if err := c.setAsleepSince("burst", time.Time{}); err != nil { // it failed
		t.Fatal(err)
	}
	c.releasePower("burst")
	if m := prepare(); !m.Draining() {
		t.Error("takes new jobs on an expired machine after its sleep command failed")
	}

	// Lifting the limit ends the drain it caused.
	if err := c.SetMaxAwake("burst", 0, "test"); err != nil {
		t.Fatal(err)
	}
	if m := prepare(); m.Draining() || m.SleepWhenDrained {
		t.Error("still draining for a limit it no longer has")
	}

	// A person's drain stays theirs, over the limit's.
	if err := c.SetMaxAwake("burst", 10*time.Minute, "test"); err != nil {
		t.Fatal(err)
	}
	prepare()
	if _, err := c.DrainMachine("burst", true, false); err != nil {
		t.Fatal(err)
	}
	if m := prepare(); !m.Draining() || m.SleepWhenDrained {
		t.Error("a person's drain ends by itself once the machine sleeps")
	}
}

func TestMaxAwakeSettingsValidationProbeAndClientVerification(t *testing.T) {
	c, _, _ := powerCoord(t)
	m := model.Machine{Name: "burst", OS: "linux", Online: true, Cores: 4, MemTotalMB: 8192, MemAvailMB: 7000}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}

	// Reject overflowing and negative max_awake_sec values before Duration conversion.
	mux := http.NewServeMux()
	c.addRoutes(mux, false)
	for _, body := range []string{
		`{"max_awake_sec":-1}`,
		`{"max_awake_sec":36028797018964568}`,
		`{"max_awake_sec":36028797018963968}`,
		`{"max_awake_sec":-36028797018963968}`,
	} {
		r := httptest.NewRequest("POST", "/machines/burst/settings", strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code == http.StatusOK {
			t.Fatalf("%s: unexpectedly accepted with 200", body)
		}
	}

	// A concurrent probe finishing after SetMaxAwake must preserve MaxAwakeSec.
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	c.probeFn = func(ctx context.Context, m model.Machine) (model.Machine, error) {
		close(probeStarted)
		<-releaseProbe
		return m, nil
	}
	probeDone := make(chan error, 1)
	go func() {
		probeDone <- c.probeRemoteSince(m, false, time.Now())
	}()
	<-probeStarted
	if err := c.SetMaxAwake(m.Name, 30*time.Minute, "test"); err != nil {
		t.Fatal(err)
	}
	close(releaseProbe)
	if err := <-probeDone; err != nil {
		t.Fatal(err)
	}
	cur, _, _ := c.store.GetMachine(m.Name)
	if cur.MaxAwakeSec != 1800 {
		t.Fatalf("probe overwrote MaxAwakeSec: got %d, want 1800", cur.MaxAwakeSec)
	}

	// Client.SetMaxAwake must fail if an older coordinator ignores max_awake_sec.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/machines/burst/settings":
			_, _ = w.Write([]byte(`{"machine":"burst"}`))
		case "/machines":
			_ = json.NewEncoder(w).Encode([]model.Machine{{Name: "burst", MaxAwakeSec: 0}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cl := &Client{base: srv.URL, http: srv.Client()}
	if err := cl.SetMaxAwake(context.Background(), "burst", 30*time.Minute); err == nil {
		t.Fatal("expected Client.SetMaxAwake error when coordinator did not store max_awake_sec")
	}
}
