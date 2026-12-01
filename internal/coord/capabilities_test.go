package coord

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// stderrOf runs f and returns what it wrote to stderr: the coordinator's log.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()
	f()
	os.Stderr = old
	w.Close()
	return <-done
}

// capFleet is a coordinator whose workers' settings are recorded, not sent.
func capFleet(t *testing.T) (*Coordinator, func(name string) worker.Capabilities) {
	t.Helper()
	var mu sync.Mutex
	sent := map[string]worker.Capabilities{}
	c, err := New(Config{StateDir: t.TempDir(), CapabilitiesFn: func(_ context.Context, m model.Machine, caps worker.Capabilities) error {
		mu.Lock()
		defer mu.Unlock()
		sent[m.Name] = caps
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	on := true
	for _, m := range []model.Machine{
		{Name: "box", OS: "linux", Arch: "amd64", Link: true, Online: true, WindowsVMs: &on, Features: []string{"linux", "amd64", "kvm", "docker", "windows", "windows-vm"}},
		{Name: "pi", OS: "linux", Arch: "arm64", Link: true, Online: true, Features: []string{"linux", "arm64", "docker"}},
		{Name: "mini", OS: "darwin", Arch: "arm64", Link: true, Online: true, Features: []string{"darwin", "arm64", "macos-vm", "macos-vm-xcode", "linux-vm", "docker"}, Docker: &model.DockerEngine{CPUs: 6, MemMB: 8192}},
	} {
		if err := c.store.UpsertMachine(m); err != nil {
			t.Fatal(err)
		}
	}
	got := func(name string) worker.Capabilities {
		for i := 0; i < 200; i++ {
			mu.Lock()
			caps, ok := sent[name]
			mu.Unlock()
			if ok {
				return caps
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("%s was never sent its settings", name)
		return worker.Capabilities{}
	}
	return c, got
}

// What a machine runs besides containers is a setting of its own: it is
// kept, logged with who changed it, sent to the machine's worker, refused
// where the machine can't have it, and turning it off takes the feature off
// the machine at once, so no job of that kind goes there.
func TestCapabilitySettingsPersistLogAndMask(t *testing.T) {
	c, sent := capFleet(t)

	if err := c.SetCapabilityFrom("pi", "windows_vms", true, "the CLI or MCP"); err == nil || !strings.Contains(err.Error(), "needs an x86_64 machine") {
		t.Fatalf("Windows VMs on an arm64 machine: %v", err)
	}
	if err := c.SetCapabilityFrom("pi", "macos_vms", true, ""); err == nil || !strings.Contains(err.Error(), "only on a Mac") {
		t.Fatalf("macOS VMs on Linux: %v", err)
	}
	if err := c.SetCapabilityFrom("box", "printers", true, ""); err == nil {
		t.Fatal("an unknown setting")
	}

	log := stderrOf(t, func() {
		if err := c.SetCapabilityFrom("box", "windows_vms", false, "the dashboard (127.0.0.1:5555)"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(log, "Windows VMs off for box, from the dashboard (127.0.0.1:5555)") {
		t.Fatalf("log: %q", log)
	}
	box, _, _ := c.store.GetMachine("box")
	if box.WindowsVMs == nil || *box.WindowsVMs || box.HasFeature("windows-vm") || box.HasFeature("windows") || !box.HasFeature("kvm") {
		t.Fatalf("box after Windows VMs off: %v %v", box.WindowsVMs, box.Features)
	}
	if caps := sent("box"); caps.WindowsVMs == nil || *caps.WindowsVMs {
		t.Fatalf("box's worker was told %+v", caps)
	}
	// Setting it to what it is logs nothing.
	if log := stderrOf(t, func() { _ = c.SetCapabilityFrom("box", "windows_vms", false, "the CLI or MCP") }); log != "" {
		t.Fatalf("no change logged %q", log)
	}

	// A fresh probe of an old worker still advertising Windows VMs keeps
	// the setting, and the feature stays off.
	probed := model.Machine{Name: "box", OS: "linux", Arch: "amd64", Link: true, Online: true, Features: []string{"linux", "kvm", "windows", "windows-vm"}}
	cur, _, _ := c.store.GetMachine("box")
	keepCoordinatorFields(&probed, cur)
	settleCapabilities(&probed)
	if probed.WindowsVMsOn() || probed.HasFeature("windows-vm") {
		t.Fatalf("a probe brought Windows VMs back: %v", probed.Features)
	}

	// A Mac: its VMs are on until turned off; off, it offers neither
	// macOS jobs nor containers.
	mini, _, _ := c.store.GetMachine("mini")
	if !mini.MacOSVMsOn() || !mini.LinuxVMOn() || mini.WindowsVMsOn() {
		t.Fatal("a Mac's defaults")
	}
	_ = c.SetCapabilityFrom("mini", "macos_vms", false, "")
	_ = c.SetCapabilityFrom("mini", "linux_vm", false, "")
	mini, _, _ = c.store.GetMachine("mini")
	if mini.HasFeature("macos-vm") || mini.HasFeature("macos-vm-xcode") || mini.HasFeature("docker") || mini.Docker != nil {
		t.Fatalf("mini with its VMs off: %v %+v", mini.Features, mini.Docker)
	}
	// The two changes are sent concurrently: wait for the last word.
	told := func() bool {
		caps := sent("mini")
		return caps.MacOSVMs != nil && !*caps.MacOSVMs && caps.LinuxVM != nil && !*caps.LinuxVM && caps.WindowsVMs == nil
	}
	for deadline := time.Now().Add(2 * time.Second); !told() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if !told() {
		t.Fatalf("mini's worker was told %+v", sent("mini"))
	}

	// Status lists each machine's capabilities with why one can't be.
	st, _ := c.Status()
	for _, m := range st.Machines {
		if m.Name != "pi" {
			continue
		}
		i := slices.IndexFunc(m.Runs, func(c model.Capability) bool { return c.Key == "windows_vms" })
		if i < 0 || m.Runs[i].On || m.Runs[i].WhyNot != "needs an x86_64 machine" {
			t.Fatalf("pi's capabilities: %+v", m.Runs)
		}
	}
}

// Windows VMs off: the machine asks for the image in vain, and a build
// lease it held goes to the next machine at once.
func TestWindowsVMsOffGetNoImageLease(t *testing.T) {
	c := leaseCoordinator(t)
	ask := func(from string) worker.WinLeaseReply {
		return c.windowsImageLease(from, worker.WinLeaseRequest{Op: "ask", Arch: "amd64", Format: 2}, time.Now())
	}
	if r := ask("desk"); r.Action != "stop" {
		t.Fatalf("a machine never turned on: %+v", r)
	}
	if r := ask("gpubox"); r.Action != "build" {
		t.Fatalf("gpubox: %+v", r)
	}
	if r := ask("workstation"); r.Action != "wait" {
		t.Fatalf("workstation waits: %+v", r)
	}
	c.capabilitiesFn = func(context.Context, model.Machine, worker.Capabilities) error { return nil }
	if err := c.SetCapabilityFrom("gpubox", "windows_vms", false, ""); err != nil {
		t.Fatal(err)
	}
	if r := c.windowsImageLease("gpubox", worker.WinLeaseRequest{Op: "progress", Arch: "amd64", Format: 2, Percent: 50}, time.Now()); r.Action != "stop" {
		t.Fatalf("an old worker's build reporting progress: %+v", r)
	}
	if r := ask("workstation"); r.Action != "build" {
		t.Fatalf("after gpubox turned Windows VMs off, workstation: %+v", r)
	}
}

// A machine from before the setting is decided by its first fresh probe,
// never by a stored one: a worker not told yet does what it did before, so
// its probe says whether it has a Windows image. Until then nothing is sent
// to it, not even to the coordinator's own machine in this process (sending
// "off" before deciding once deleted that machine's image), and the first
// thing it is sent is the decision. A machine that already had a decision
// keeps it, masked at the start.
func TestWindowsVMsMigration(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	probes := map[string][]string{
		"flowbox": {"linux", "kvm", "windows", "windows-vm"}, // its image is ready
		"pibox":   {"linux", "kvm"},                          // downloading still, or none
	}
	c, err := New(Config{StateDir: t.TempDir(),
		CapabilitiesFn: func(_ context.Context, m model.Machine, caps worker.Capabilities) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, m.Name+" "+strings.Join(caps.Args(), " "))
			return nil
		},
		ProbeFn: func(_ context.Context, m model.Machine) (model.Machine, error) {
			return model.Machine{Name: m.Name, OS: "linux", Arch: "amd64", Link: true, Features: probes[m.Name]}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	off := false
	for _, m := range []model.Machine{
		// The stored probe says no image (another build's, or stale): it
		// must not decide.
		{Name: "coordbox", SSHHost: "local", OS: "linux", Arch: "amd64", Online: true, Features: []string{"kvm"}},
		{Name: "flowbox", OS: "linux", Arch: "amd64", Link: true, Online: true, Features: []string{"kvm"}},
		{Name: "pibox", OS: "linux", Arch: "amd64", Link: true, Online: true, Features: []string{"kvm", "windows-vm"}},
		{Name: "set", OS: "linux", Arch: "amd64", Link: true, Online: true, WindowsVMs: &off, Features: []string{"kvm", "windows-vm"}},
	} {
		_ = c.store.UpsertMachine(m)
	}
	sentNow := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}

	// The coordinator starts: nothing is decided and nothing undecided is told.
	c.migrateCapabilities()
	c.applyLocalCapabilities()
	for _, n := range []string{"coordbox", "flowbox", "pibox"} {
		c.applyCapabilities(n, false) // as when it connects
		if m, _, _ := c.store.GetMachine(n); m.WindowsVMs != nil {
			t.Fatalf("%s decided from a stored probe: %v", n, *m.WindowsVMs)
		}
	}
	if s := sentNow(); len(s) != 0 {
		t.Fatalf("told undecided machines %q", s)
	}
	if m, _, _ := c.store.GetMachine("set"); m.HasFeature("windows-vm") {
		t.Error("a machine set off kept its Windows feature at the start")
	}

	// Fresh probes decide, and the machine is told what was decided.
	cb, _, _ := c.store.GetMachine("coordbox")
	c.storeLocalProbe(cb, model.Machine{Name: "coordbox", SSHHost: "local", OS: "linux", Arch: "amd64", Features: []string{"linux", "kvm", "windows", "windows-vm"}})
	for _, n := range []string{"flowbox", "pibox"} {
		m, _, _ := c.store.GetMachine(n)
		if err := c.probeRemote(m, true); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]bool{"coordbox": true, "flowbox": true, "pibox": false}
	for name, on := range want {
		m, _, _ := c.store.GetMachine(name)
		if m.WindowsVMs == nil || *m.WindowsVMs != on {
			t.Errorf("%s: Windows VMs %v, want %v", name, m.WindowsVMs, on)
		}
	}
	wantSent := []string{
		"coordbox windows_vms=on macos_vms=on linux_vm=on",
		"flowbox windows_vms=on macos_vms=on linux_vm=on",
		"pibox windows_vms=off macos_vms=on linux_vm=on",
	}
	for i := 0; i < 200 && len(sentNow()) < len(wantSent); i++ {
		time.Sleep(5 * time.Millisecond)
	}
	got := sentNow()
	slices.Sort(got)
	if !slices.Equal(got, wantSent) {
		t.Fatalf("told %q, want %q", got, wantSent)
	}

	// Decided once: a later probe doesn't decide again.
	probes["pibox"] = append(probes["pibox"], "windows-vm")
	m, _, _ := c.store.GetMachine("pibox")
	_ = c.probeRemote(m, true)
	if m, _, _ := c.store.GetMachine("pibox"); m.WindowsVMsOn() || m.HasFeature("windows-vm") {
		t.Error("pibox's later probe turned Windows VMs on")
	}
}

// The dashboard changes a capability only from this machine with its
// header, and answers the machine's capabilities; a joined machine changes
// only its own over HTTPS.
func TestCapabilityFromTheDashboardAndTheMachineItself(t *testing.T) {
	c, cfg := remoteFleet(t)
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", OS: "linux", Arch: "amd64", Link: true, Online: true, Features: []string{"kvm"}})
	_ = c.store.UpsertMachine(model.Machine{Name: "laptop", OS: "linux", Arch: "amd64", Link: true, Online: true, Features: []string{"kvm"}})
	c.capabilitiesFn = func(context.Context, model.Machine, worker.Capabilities) error { return nil }

	srv := httptest.NewServer(c.WebHandler())
	defer srv.Close()
	post := func(body string, header bool) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/capability", strings.NewReader(body))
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
	if code := post(`{"machine":"laptop","key":"windows_vms","on":true}`, false); code != http.StatusForbidden {
		t.Fatalf("without the dashboard's header: %d", code)
	}
	if code := post(`{"machine":"laptop","on":true}`, true); code != http.StatusBadRequest {
		t.Fatalf("without a key: %d", code)
	}
	if code := post(`{"machine":"laptop","key":"macos_vms","on":true}`, true); code != http.StatusConflict {
		t.Fatalf("macOS VMs on Linux: %d", code)
	}
	if code := post(`{"machine":"laptop","key":"windows_vms","on":true}`, true); code != 200 {
		t.Fatalf("Windows VMs on: %d", code)
	}
	if m, _, _ := c.store.GetMachine("laptop"); !m.WindowsVMsOn() {
		t.Fatal("the dashboard's Windows VMs on didn't stick")
	}

	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := cl.SetCapability(ctx, "gpubox", "windows_vms", true); err != nil {
		t.Fatalf("gpubox turning on its own Windows VMs: %v", err)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); !m.WindowsVMsOn() {
		t.Fatal("gpubox's own setting didn't stick")
	}
	if err := cl.SetCapability(ctx, "laptop", "windows_vms", false); err == nil || !strings.Contains(err.Error(), "only its own") {
		t.Fatalf("gpubox turning off the laptop's Windows VMs: %v", err)
	}
}
