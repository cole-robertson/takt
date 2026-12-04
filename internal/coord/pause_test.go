package coord

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

func TestAPauseOutlastsARestartAndResumeEndsIt(t *testing.T) {
	dir := t.TempDir()
	c, err := New(Config{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Online: true, Cores: 12})
	_ = c.store.UpsertMachine(model.Machine{Name: "workstation", Coordinator: true, Online: true, Cores: 24})
	m, err := stopUsing(c, "gpubox", true)
	if err != nil || !m.Paused() {
		t.Fatalf("pause: %+v %v", m, err)
	}
	since := m.PausedSince
	if again, _ := stopUsing(c, "gpubox", true); !again.PausedSince.Equal(since) {
		t.Fatalf("pausing again moved its start from %v to %v", since, again.PausedSince)
	}
	// The coordinator's own machine pauses like any other.
	if own, err := stopUsing(c, "workstation", true); err != nil || !own.Paused() || !own.Coordinator {
		t.Fatalf("pause the coordinator's machine: %+v %v", own, err)
	}
	// A fresh probe of gpubox keeps the pause: only pause and resume change it.
	probed := model.Machine{Name: "gpubox", Online: true, Cores: 12}
	cur, _, _ := c.store.GetMachine("gpubox")
	keepCoordinatorFields(&probed, cur)
	if !probed.Paused() {
		t.Fatal("a probe dropped the pause")
	}
	if _, err := stopUsing(c, "nope", true); err == nil {
		t.Fatal("paused a machine that doesn't exist")
	}
	c.Close()

	c2, err := New(Config{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	for _, name := range []string{"gpubox", "workstation"} {
		if m, _, _ := c2.store.GetMachine(name); !m.Paused() {
			t.Fatalf("%s isn't paused after a restart", name)
		}
	}
	st, _ := c2.Status()
	for _, m := range st.Machines {
		if m.Name == "gpubox" && m.State != model.StateMachineStopped {
			t.Fatalf("status calls paused gpubox %q", m.State)
		}
	}
	if m, err := stopUsing(c2, "gpubox", false); err != nil || m.Paused() {
		t.Fatalf("resume: %+v %v", m, err)
	}
}

func TestAPausedMachineIsNeitherSleptNorWoken(t *testing.T) {
	c, slept, woke := powerCoord(t)
	now := time.Now()
	gpubox := model.Machine{Name: "gpubox", OS: "linux", Online: true, Cores: 12, MemTotalMB: 31000, MemAvailMB: 28000,
		Features: []string{"linux"}, Power: ready(), AutoSleep: true, PausedSince: now.Add(-time.Hour)}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{gpubox}, nil, nil, nil, now)
	c.lastBusy["gpubox"] = now.Add(-AutoSleepAfter - time.Minute)
	c.powerTickLocked([]model.Machine{gpubox}, nil, nil, nil, now)
	c.mu.Unlock()
	if n := got(slept); n != "" {
		t.Fatalf("paused %s went to sleep", n)
	}
	// Asleep (paused after Takt put it to sleep), and a job only it runs is queued.
	gpubox.Online, gpubox.AsleepSince = false, now
	job := model.Job{ID: "j", Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"linux"}}}
	c.mu.Lock()
	c.powerTickLocked([]model.Machine{gpubox}, nil, []model.Job{job}, nil, now)
	c.mu.Unlock()
	if n := got(woke); n != "" {
		t.Fatalf("paused %s was woken for work", n)
	}
}

func TestAMachinePausesOnlyItselfOverHTTPS(t *testing.T) {
	c, cfg := remoteFleet(t)
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Online: true, Cores: 12})
	_ = c.store.UpsertMachine(model.Machine{Name: "workstation", Coordinator: true, Online: true, Cores: 24})
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// No machine named: the token's own, gpubox.
	res, err := cl.SetPaused(ctx, "", true)
	if err != nil || res.Machine.Name != "gpubox" || !res.Machine.Paused() {
		t.Fatalf("gpubox pausing itself: %+v %v", res, err)
	}
	if res, err := cl.SetPaused(ctx, "gpubox", false); err != nil || res.Machine.Paused() {
		t.Fatalf("gpubox resuming itself by name: %+v %v", res, err)
	}
	// Another machine: refused, and left alone.
	_, err = cl.SetPaused(ctx, "workstation", true)
	if err == nil || !strings.Contains(err.Error(), "only its own") {
		t.Fatalf("gpubox pausing the coordinator's machine: %v", err)
	}
	if m, _, _ := c.store.GetMachine("workstation"); m.Paused() {
		t.Fatal("gpubox paused the coordinator's machine")
	}
	ms, err := cl.Machines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.State == "" {
			t.Fatalf("machines lists %s without its state", m.Name)
		}
	}

	// The coordinator's own socket pauses any machine, and needs a name.
	srv := httptest.NewServer(c.routes())
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/pause", "application/json", strings.NewReader(`{"machine":"gpubox"}`))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("socket pause of gpubox: %v %v", resp, err)
	}
	resp.Body.Close()
	if m, _, _ := c.store.GetMachine("gpubox"); !m.Paused() {
		t.Fatal("the socket's pause didn't stick")
	}
	resp, err = http.Post(srv.URL+"/resume", "application/json", strings.NewReader(`{}`))
	if err != nil || resp.StatusCode != 400 {
		t.Fatalf("socket resume with no machine: %v %v", resp, err)
	}
	resp.Body.Close()
}

func TestTheDashboardPausesFromThisMachineOnly(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Online: true, Cores: 12})
	srv := httptest.NewServer(c.WebHandler())
	defer srv.Close()
	post := func(path string, header bool) int {
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(`{"machine":"gpubox"}`))
		if header {
			req.Header.Set("X-Takt", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post("/api/pause", false); code != http.StatusForbidden {
		t.Fatalf("pause without the X-Takt header: %d", code)
	}
	if code := post("/api/pause", true); code != 200 {
		t.Fatalf("pause: %d", code)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); !m.Paused() {
		t.Fatal("the dashboard's pause didn't stick")
	}
	if code := post("/api/resume", true); code != 200 {
		t.Fatalf("resume: %d", code)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); m.Paused() {
		t.Fatal("the dashboard's resume didn't stick")
	}
}

func TestAJobThatFitsOnlyStoppedMachinesSaysSo(t *testing.T) {
	now := time.Now()
	ms := []model.MachineStatus{
		{Machine: model.Machine{Name: "workstation", Hostname: "workstation", Coordinator: true, OS: "linux", Cores: 24, MemTotalMB: 61440, MemAvailMB: 50000, Online: true, Features: []string{"linux"}}},
		{Machine: model.Machine{Name: "build-mac", OS: "darwin", Cores: 10, MemTotalMB: 16384, MemAvailMB: 12000, Online: true,
			Features: []string{"darwin", "macos-vm"}, PausedSince: now.Add(-time.Hour)}},
	}
	usage := map[string]sched.Usage{}
	mac := model.Job{ID: "ios", Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"darwin"}}}
	if got := explainWaitReason(mac, ms, usage, "", nil, false, now); got != "waits for build-mac to run jobs again (its Run jobs here is off; takt machine set build-mac --jobs on turns it on)" {
		t.Fatalf("wait reason %q", got)
	}
	// Every machine stopped, no feature asked.
	ms[0].PausedSince = now
	plain := model.Job{ID: "any", Needs: model.Needs{Cores: 1, MemMB: 512}}
	if got := explainWaitReason(plain, ms, usage, "", nil, false, now); got != "waits for workstation or build-mac to run jobs again (their Run jobs here is off; takt machine set <machine> --jobs on turns it on)" {
		t.Fatalf("wait reason %q", got)
	}
	// A --here job only the coordinator's machine runs names it by its hostname.
	here := model.Job{ID: "here", Here: true, Needs: model.Needs{Cores: 1, MemMB: 512, Features: []string{"on:workstation"}}}
	if got := explainWaitReason(here, ms, usage, "", nil, false, now); got != "waits for workstation to run jobs again (its Run jobs here is off; takt machine set workstation --jobs on turns it on)" {
		t.Fatalf("wait reason %q", got)
	}
	// With one machine free, what holds it says more; the stopped one comes last.
	ms[0].PausedSince = time.Time{}
	usage["workstation"] = sched.Usage{Cores: 48}
	ms[0].CPUUsePct = 99
	got := explainWaitReason(plain, ms, usage, "", nil, false, now)
	if !strings.HasPrefix(got, "workstation: ") || !strings.Contains(got, "build-mac: jobs off since") {
		t.Fatalf("wait reason %q", got)
	}
}

func TestAutoSleepFromTheDashboardAndFromTheMachineItself(t *testing.T) {
	c, cfg := remoteFleet(t)
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Online: true, Cores: 12, Power: ready()})
	_ = c.store.UpsertMachine(model.Machine{Name: "homeserver", Online: true, Cores: 4, Power: ready()})
	_ = c.store.UpsertMachine(model.Machine{Name: "build-mac", Online: true, Cores: 10})

	// The dashboard, with its header, calls what takt machine set does.
	srv := httptest.NewServer(c.WebHandler())
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/api/auto-sleep", strings.NewReader(`{"machine":"homeserver","on":true}`))
	req.Header.Set("X-Takt", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("dashboard auto-sleep: %v %v", resp, err)
	}
	resp.Body.Close()
	if m, _, _ := c.store.GetMachine("homeserver"); !m.AutoSleep {
		t.Fatal("the dashboard's auto-sleep didn't stick")
	}
	// Status says which machines can't sleep, and why; never the coordinator's.
	st, _ := c.Status()
	why := map[string]string{}
	for _, m := range st.Machines {
		why[m.Name] = m.SleepWhyNot
	}
	if why["homeserver"] != "" || why["workstation"] != "" || why["build-mac"] == "" {
		t.Fatalf("sleep_why_not: %q", why)
	}

	// Over HTTPS gpubox sets its own auto-sleep, never another machine's.
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := cl.SetAutoSleep(ctx, "gpubox", true); err != nil {
		t.Fatalf("gpubox turning on its own auto-sleep: %v", err)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); !m.AutoSleep {
		t.Fatal("gpubox's own auto-sleep didn't stick")
	}
	if err := cl.SetAutoSleep(ctx, "homeserver", false); err == nil || !strings.Contains(err.Error(), "only its own") {
		t.Fatalf("gpubox turning off homeserver's auto-sleep: %v", err)
	}
	if m, _, _ := c.store.GetMachine("homeserver"); !m.AutoSleep {
		t.Fatal("gpubox changed homeserver's auto-sleep")
	}
}
