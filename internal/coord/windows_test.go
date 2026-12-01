package coord

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/registry"
	"takt.now/takt/internal/sched"
	"takt.now/takt/internal/worker"
)

// A Windows job's VM joins with a token minted for it: bound to its name
// from the start, marking it as that job's, and gone with the job.
func TestOneJobTokens(t *testing.T) {
	ts := &tokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}
	j := model.Job{ID: "20261201-101500-ab12cd34"}
	name := winVMMachine(j)
	if name != "win-ab12cd34-r0" {
		t.Fatalf("name %s", name)
	}
	tok, err := ts.mintFor(name, j.ID, "workstation")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ts.auth(tok, link.Hello{Machine: "desktop-xyz"}); err != nil || got != name {
		t.Fatalf("auth: %q %v", got, err)
	}
	if ts.ephemeralJob(name) != j.ID || ts.ephemeralJob("workstation") != "" {
		t.Fatal("ephemeralJob")
	}
	ts.drop(name)
	if _, err := ts.auth(tok, link.Hello{Machine: name}); err == nil {
		t.Fatal("a dropped VM's token still joined")
	}
}

func leaseCoordinator(t *testing.T) *Coordinator {
	t.Helper()
	t.Setenv("TAKT_WINDOWS_VMS", "off")
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	on := true
	for _, m := range []model.Machine{{Name: "workstation", SSHHost: "local", Online: true, WindowsVMs: &on}, {Name: "gpubox", Link: true, Online: true, WindowsVMs: &on}, {Name: "laptop", Link: true, Online: true, PausedSince: time.Now(), WindowsVMs: &on}, {Name: "desk", Link: true, Online: true}} {
		if err := c.store.UpsertMachine(m); err != nil {
			t.Fatal(err)
		}
	}
	c.registry = &registry.Server{Dir: t.TempDir(), MinFreeBytes: 1}
	return c
}

// One host builds; the others wait and see how far it is; a stopped
// machine gets nothing; a silent leaseholder loses the lease; once the
// image is in the registry, everyone pulls it; when the registry can't
// hold it, every host builds its own.
func TestWindowsImageLease(t *testing.T) {
	c := leaseCoordinator(t)
	now := time.Now()
	ask := func(from, op string, extra ...func(*worker.WinLeaseRequest)) worker.WinLeaseReply {
		req := worker.WinLeaseRequest{Op: op, Arch: "amd64", Format: 2}
		for _, f := range extra {
			f(&req)
		}
		return c.windowsImageLease(from, req, now)
	}
	if r := ask("laptop", "ask"); r.Action != "stop" {
		t.Fatalf("stopped machine: %+v", r)
	}
	if r := ask("gpubox", "ask"); r.Action != "build" {
		t.Fatalf("first: %+v", r)
	}
	ask("gpubox", "progress", func(r *worker.WinLeaseRequest) { r.Detail, r.Percent = "downloading Windows 34% of 7.7 GB", 34 })
	if r := ask("workstation", "ask"); r.Action != "wait" || r.Holder != "gpubox" || r.Percent != 34 {
		t.Fatalf("second: %+v", r)
	}
	if r := ask("gpubox", "ask"); r.Action != "build" {
		t.Fatalf("the holder asking again: %+v", r)
	}
	// gpubox goes silent; workstation takes over.
	now = now.Add(WinLeaseStale + time.Minute)
	if r := ask("workstation", "ask"); r.Action != "build" {
		t.Fatalf("stale lease: %+v", r)
	}
	// The registry holds the image: workstation pushes, everyone pulls; the
	// coordinator's own machine gets the registry's address with it.
	r := ask("workstation", "share", func(r *worker.WinLeaseRequest) { r.Size = 1 << 20 })
	if !r.Share {
		t.Fatalf("share: %+v", r)
	}
	if err := writeTag(c.registry.Dir, worker.WinImageRepo, worker.WinImageTag(2, "amd64")); err != nil {
		t.Fatal(err)
	}
	ask("workstation", "done")
	if r := ask("gpubox", "ask"); r.Action != "pull" || r.Tag != "f2-amd64" || r.Registry != nil {
		t.Fatalf("pull: %+v", r)
	}
	if r := ask("gpubox", "ask", func(r *worker.WinLeaseRequest) { r.Format = 3 }); r.Action != "build" {
		t.Fatalf("a new format builds anew: %+v", r)
	}
	// Too big for the registry: each host builds its own.
	if r := ask("gpubox", "share", func(r *worker.WinLeaseRequest) { r.Format, r.Size = 3, 1<<62 }); r.Share {
		t.Fatalf("share too big: %+v", r)
	}
	if r := ask("workstation", "ask", func(r *worker.WinLeaseRequest) { r.Format = 3 }); r.Action != "build" {
		t.Fatalf("local builds: %+v", r)
	}
}

func writeTag(dir, repo, tag string) error {
	p := filepath.Join(dir, "repos", filepath.FromSlash(repo), "_tags", tag)
	if err := mkdirAll(filepath.Dir(p)); err != nil {
		return err
	}
	return writeFile(p, "sha256:"+strings.Repeat("0", 64))
}

// A failed image build is one line in the event log until dismissed or
// retried; status lists it; job VMs never show among the machines.
func TestEventsAndJobVMsInStatus(t *testing.T) {
	c := leaseCoordinator(t)
	if err := c.store.UpsertMachine(model.Machine{Name: "win-ab12cd34-r0", Link: true, Online: true, OS: "windows", EphemeralJob: "20261201-101500-ab12cd34"}); err != nil {
		t.Fatal(err)
	}
	id, err := c.addEvent("gpubox", WorkerEvent{Kind: "image", Text: "the Windows image build failed: no answer; Takt tries again at 15:04"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.Status()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Events) != 1 || st.Events[0].ID != id || st.Events[0].Machine != "gpubox" || !st.Events[0].Retryable {
		t.Fatalf("events %+v", st.Events)
	}
	for _, m := range st.Machines {
		if m.EphemeralJob != "" {
			t.Fatalf("a job VM in status: %s", m.Name)
		}
	}
	raw, _ := json.Marshal(st.Events[0])
	for _, k := range []string{`"id":`, `"machine":"gpubox"`, `"kind":"image"`, `"text":`, `"at":`, `"retryable":true`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("event JSON %s has no %s", raw, k)
		}
	}

	web := httptest.NewServer(c.WebHandler())
	defer web.Close()
	post := func(path string, xtakt bool) int {
		req, _ := http.NewRequest("POST", web.URL+path, nil)
		if xtakt {
			req.Header.Set("X-Takt", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post("/api/events/1/dismiss", false); code != http.StatusForbidden {
		t.Fatalf("without X-Takt: %d", code)
	}
	if code := post("/api/events/1/dismiss", true); code != http.StatusOK {
		t.Fatalf("dismiss: %d", code)
	}
	if st, _ := c.Status(); len(st.Events) != 0 {
		t.Fatalf("dismissed event still listed: %+v", st.Events)
	}
	// Retrying an event of a machine that isn't connected says so.
	id2, _ := c.addEvent("gpubox", WorkerEvent{Kind: "image", Text: "failed again"})
	if code := post("/api/events/"+itoa(id2)+"/retry", true); code != http.StatusConflict {
		t.Fatalf("retry on a disconnected machine: %d", code)
	}
	// The coordinator's own machine retries in place.
	id3, _ := c.addEvent("workstation", WorkerEvent{Kind: "image", Text: "failed on workstation"})
	if code := post("/api/events/"+itoa(id3)+"/retry", true); code != http.StatusOK {
		t.Fatalf("retry on workstation: %d", code)
	}
	// An image that is ready clears its machine's events.
	c.windowsImageLease("gpubox", worker.WinLeaseRequest{Op: "ready", Arch: "amd64", Format: 2}, time.Now())
	if st, _ := c.Status(); len(st.Events) != 0 {
		t.Fatalf("events after the image is ready: %+v", st.Events)
	}
}

// The scheduler never places a job on a Windows job's own VM.
func TestJobVMsTakeNoPlacedJobs(t *testing.T) {
	vm := model.Machine{Name: "win-ab12cd34-r0", Link: true, Online: true, OS: "windows", Cores: 2, MemTotalMB: 4096, MemAvailMB: 3000,
		Features: []string{"windows", "amd64"}, EphemeralJob: "x"}
	j := model.Job{Needs: model.Needs{Cores: 1, MemMB: 512, Features: []string{"windows"}}, Here: true}
	if sched.MachineFitsStatic(vm, j, j.Needs, time.Now()) {
		t.Fatal("placed on a job VM")
	}
}
