package coord

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
	"takt.now/takt/internal/worker"
)

// vmStops records the job VMs a coordinator destroyed, as "host job rN".
type vmStops struct {
	mu  sync.Mutex
	all []string
}

func (s *vmStops) stop(host model.Machine, job string, attempt int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = append(s.all, fmt.Sprintf("%s %s r%d", host.Name, job, attempt))
}

func (s *vmStops) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.all...)
}

func winJob(id string, retries int, machine string) model.Job {
	return model.Job{ID: id, Kind: "check", Command: "cmd /c ver", State: model.StateRunning, Machine: machine, VM: sched.VMWindows,
		Retries: retries, Needs: model.Needs{Features: []string{"windows"}}, SnapshotRef: "abc", RepoID: "r", StartedAt: time.Now()}
}

// startVM records what runWindowsVMJob leaves while j's attempt runs in a
// VM on host: the token minted for it, and its worker's machine.
func startVM(t *testing.T, c *Coordinator, j model.Job, host string) string {
	t.Helper()
	name := winVMMachine(j)
	if _, err := c.tokens.mintFor(name, j.ID, host); err != nil {
		t.Fatal(err)
	}
	if err := c.store.UpsertMachine(model.Machine{Name: name, Link: true, Online: true, OS: "windows", EphemeralJob: j.ID}); err != nil {
		t.Fatal(err)
	}
	return name
}

// The coordinator restarting before the job started on its Windows VM's
// worker (the VM was booting) ends that attempt: the VM goes, its worker is
// forgotten, and the job goes back to the queue on a new attempt with no
// retry counted.
func TestCoordinatorRestartEndsWindowsVMAttempt(t *testing.T) {
	t.Setenv("TAKT_WINDOWS_VMS", "off")
	dir := t.TempDir()
	c1, err := New(Config{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	on := true
	_ = c1.store.UpsertMachine(model.Machine{Name: "workstation", SSHHost: "local", Online: true, OS: "linux", WindowsVMs: &on})
	j := winJob("20261201-010502-fc078545", 0, "workstation")
	j.LogPath = filepath.Join(dir, "job.log")
	if err := c1.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	name := startVM(t, c1, j, "workstation")
	c1.Close()

	c2, err := New(Config{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	var stops vmStops
	c2.stopWinVMFn = stops.stop
	c2.reattachRunningJobs()
	deadline := time.Now().Add(5 * time.Second)
	var got model.Job
	for time.Now().Before(deadline) {
		got, _, _ = c2.store.GetJob(j.ID)
		if got.State == model.StateQueued {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got.State != model.StateQueued || got.Attempt() != 1 || got.Retries != 0 || got.Machine != "" || got.VM != "" {
		t.Fatalf("job after restart: %+v", got)
	}
	if want := []string{"workstation " + j.ID + " r0"}; fmt.Sprint(stops.list()) != fmt.Sprint(want) {
		t.Fatalf("destroyed %v, want %v", stops.list(), want)
	}
	if _, ok, _ := c2.store.GetMachine(name); ok {
		t.Fatal("the lost attempt's VM worker is still a machine")
	}
	if c2.tokens.ephemeralJob(name) != "" {
		t.Fatal("the lost attempt's VM token still works")
	}
	if log, _ := os.ReadFile(j.LogPath); !strings.Contains(string(log), "went back to the queue") || strings.Contains(string(log), name) {
		t.Fatalf("job log: %q", log)
	}
}

// A job whose attempt in a Windows VM was lost and that now runs elsewhere
// (here, natively on a Windows machine) no longer owns that VM: the
// reconcile destroys it and forgets its worker. A VM of a job's current
// attempt stays; a VM worker whose job is over goes.
func TestReconcileEndsVMsOfOldAttempts(t *testing.T) {
	c := leaseCoordinator(t)
	var stops vmStops
	c.stopWinVMFn = stops.stop
	_ = c.store.UpsertMachine(model.Machine{Name: "zenbook-windows", Link: true, Online: true, OS: "windows"})

	retried := winJob("20261201-010502-fc078545", 0, "workstation")
	oldVM := startVM(t, c, retried, "workstation")
	retried.Retries, retried.Machine, retried.VM = 1, "zenbook-windows", ""
	running := winJob("20261201-020000-aaaaaaaa", 0, "gpubox")
	curVM := startVM(t, c, running, "gpubox")
	done := winJob("20261201-030000-bbbbbbbb", 0, "workstation")
	doneVM := startVM(t, c, done, "workstation")
	done.State = model.StateDone
	c.tokens.drop(doneVM) // its token went; its machine record didn't
	for _, j := range []model.Job{retried, running, done} {
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
	}

	c.reconcileWindowsVMs()
	if want := []string{"workstation " + retried.ID + " r0"}; fmt.Sprint(stops.list()) != fmt.Sprint(want) {
		t.Fatalf("destroyed %v, want %v", stops.list(), want)
	}
	for name, want := range map[string]bool{oldVM: false, curVM: true, doneVM: false} {
		if _, ok, _ := c.store.GetMachine(name); ok != want {
			t.Errorf("%s still a machine: %v, want %v", name, ok, want)
		}
	}
	if c.tokens.ephemeralJob(curVM) != running.ID || c.tokens.ephemeralJob(oldVM) != "" {
		t.Fatal("tokens")
	}
}

// A job VM's worker is no machine: a probe of it (which says nothing of
// its job) keeps it marked as the job's, so it stays out of status, the
// capabilities and placement, and is sent no settings.
func TestJobVMWorkerNeverListedAsAMachine(t *testing.T) {
	c := leaseCoordinator(t)
	j := winJob("20261201-010502-fc078545", 0, "workstation")
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	name := startVM(t, c, j, "workstation")
	vm, _, _ := c.store.GetMachine(name)
	c.probeFn = func(context.Context, model.Machine) (model.Machine, error) {
		return model.Machine{Name: name, Link: true, OS: "windows", Arch: "amd64", Cores: 4, MemTotalMB: 8192, MemAvailMB: 6000,
			Features: []string{"windows", "amd64", "powershell"}}, nil
	}
	var told []string
	var mu sync.Mutex
	c.capabilitiesFn = func(_ context.Context, m model.Machine, _ worker.Capabilities) error {
		mu.Lock()
		told = append(told, m.Name)
		mu.Unlock()
		return nil
	}
	if err := c.probeRemote(vm, false); err != nil {
		t.Fatal(err)
	}
	c.applyCapabilities(name, false)
	c.applyInteractive(name)
	if got, _, _ := c.store.GetMachine(name); got.EphemeralJob != j.ID || got.WindowsVMs != nil {
		t.Fatalf("after a probe: %+v", got)
	}
	time.Sleep(50 * time.Millisecond) // a decided setting is sent from a goroutine
	mu.Lock()
	if len(told) != 0 {
		t.Fatalf("settings sent to %v", told)
	}
	mu.Unlock()

	st, err := c.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range st.Machines {
		if m.Name == name {
			t.Fatal("a job VM in status")
		}
	}
	caps, err := c.Capabilities()
	if err != nil {
		t.Fatal(err)
	}
	for _, fc := range append(caps.Capabilities, caps.Any) {
		for _, a := range fc.Available {
			if a.Machine == name {
				t.Fatalf("a job VM provides %s", fc.Name)
			}
		}
		for _, p := range fc.Possible {
			if p.Machine == name {
				t.Fatalf("a job VM could provide %s", fc.Name)
			}
		}
	}
	got, _, _ := c.store.GetMachine(name)
	other := model.Job{Needs: model.Needs{Cores: 1, MemMB: 512, Features: []string{"windows"}}, SnapshotRef: "abc"}
	if sched.MachineFitsStatic(got, other, other.Needs, time.Now()) {
		t.Fatal("another job fits on a job VM")
	}
}

// A Windows VM job is the host's: how it ends is recorded under the host
// (history, sizing, success), and what its VM's worker reports shows under
// the host too.
func TestWindowsVMJobRecordedUnderItsHost(t *testing.T) {
	c := leaseCoordinator(t)
	j := winJob("20261201-010502-fc078545", 0, "workstation")
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	name := startVM(t, c, j, "workstation")
	vm, _, _ := c.store.GetMachine(name)
	c.finishJob(j.ID, model.StateDone, 0, 900, 1, 2, "", "", vm)

	hist, err := c.store.LoadHistoryStats()
	if err != nil {
		t.Fatal(err)
	}
	for k := range hist {
		if strings.HasSuffix(k, "\x00"+name) {
			t.Fatalf("history under the VM's worker: %q", k)
		}
	}
	if _, ok := hist["check\x00workstation"]; !ok {
		t.Fatalf("no history under the host: %v", hist)
	}
	if host, _, _ := c.store.GetMachine("workstation"); host.LastSuccessAt.IsZero() {
		t.Fatal("the host's success wasn't recorded")
	}
	if got, _, _ := c.store.GetJob(j.ID); got.Machine != "workstation" || got.Where() != "workstation (Windows VM)" {
		t.Fatalf("job %+v", got)
	}
	if _, err := c.addEvent(name, WorkerEvent{Kind: "job", Text: "something happened"}); err != nil {
		t.Fatal(err)
	}
	if evs, _ := c.store.ListEvents(10); len(evs) != 1 || evs[0].Machine != "workstation" {
		t.Fatalf("events %+v", evs)
	}
}

// Status shows each VM job under the physical machine that runs it, with
// its VM kind, and counts its reservation there.
func TestVMJobsShowUnderTheirHost(t *testing.T) {
	c := leaseCoordinator(t)
	docker := &model.DockerEngine{CPUs: 6, MemMB: 8192}
	_ = c.store.UpsertMachine(model.Machine{Name: "mac", Link: true, Online: true, OS: "darwin", Arch: "arm64", Cores: 10, MemTotalMB: 16384, Docker: docker})
	jobs := []model.Job{
		winJob("20261201-010000-00000001", 0, "workstation"),
		{ID: "20261201-010000-00000002", Kind: "mac", State: model.StateRunning, Machine: "mac", SnapshotRef: "abc", Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"darwin"}}},
		{ID: "20261201-010000-00000003", Kind: "ct", State: model.StateRunning, Machine: "mac", SnapshotRef: "abc", Container: &model.Container{}, Needs: model.Needs{Cores: 2, MemMB: 2048}},
	}
	jobs[0].VM = "" // started before jobs recorded their VM
	jobs[0].Needs.Cores, jobs[0].Needs.MemMB = 4, 8192
	for _, j := range jobs {
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
	}
	startVM(t, c, jobs[0], "workstation")
	st, err := c.Status()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{jobs[0].ID: "workstation (Windows VM)", jobs[1].ID: "mac (macOS VM)", jobs[2].ID: "mac (Linux VM)"}
	for _, r := range st.Running {
		if r.Where() != want[r.ID] {
			t.Errorf("%s: %q, want %q", r.ID, r.Where(), want[r.ID])
		}
	}
	for _, m := range st.Machines {
		switch m.Name {
		case "workstation":
			if m.RunningJobs != 1 || m.ReservedCores < 4 {
				t.Errorf("workstation: %d jobs, %d cores", m.RunningJobs, m.ReservedCores)
			}
		case "mac":
			if m.RunningJobs != 2 {
				t.Errorf("mac: %d jobs", m.RunningJobs)
			}
		}
	}
}
