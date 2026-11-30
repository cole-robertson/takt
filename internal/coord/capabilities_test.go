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
	if caps := sent("mini"); caps.MacOSVMs == nil || *caps.MacOSVMs || caps.LinuxVM == nil || *caps.LinuxVM || *caps.WindowsVMs {
		t.Fatalf("mini's worker was told %+v", caps)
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

// When the coordinator starts on a fleet from before the setting, a machine
// with a Windows image (its last probe advertised Windows VMs) keeps them
// on; every other machine has them off, so downloads still going stop. A
// machine first seen later is decided by its first probe the same way.
func TestWindowsVMsMigration(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir(), CapabilitiesFn: func(context.Context, model.Machine, worker.Capabilities) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	off := false
	for _, m := range []model.Machine{
		{Name: "coordbox", SSHHost: "local", OS: "linux", Arch: "amd64", Online: true, Features: []string{"kvm", "windows", "windows-vm"}},
		{Name: "flowbox", OS: "linux", Arch: "amd64", Link: true, Online: true, Features: []string{"kvm"},
			Readiness: []model.ReadyItem{{What: "Windows image", Detail: "downloading 12%"}}},
		{Name: "set", OS: "linux", Arch: "amd64", Link: true, Online: true, WindowsVMs: &off, Features: []string{"kvm", "windows-vm"}},
		{Name: "mac", OS: "darwin", Arch: "arm64", Link: true, Online: true},
	} {
		_ = c.store.UpsertMachine(m)
	}
	c.migrateCapabilities()
	want := map[string]bool{"coordbox": true, "flowbox": false, "set": false, "mac": false}
	for name, on := range want {
		m, _, _ := c.store.GetMachine(name)
		if m.WindowsVMs == nil || *m.WindowsVMs != on {
			t.Errorf("%s: Windows VMs %v, want %v", name, m.WindowsVMs, on)
		}
	}
	if m, _, _ := c.store.GetMachine("set"); m.HasFeature("windows-vm") {
		t.Error("a machine set off kept its Windows feature")
	}
	// Decided once: a later probe doesn't decide again.
	m, _, _ := c.store.GetMachine("flowbox")
	m.Features = append(m.Features, "windows-vm")
	settleCapabilities(&m)
	if m.WindowsVMsOn() {
		t.Error("flowbox's later probe turned Windows VMs on")
	}
	// A machine nobody has seen decides on its first probe.
	fresh := model.Machine{Name: "new", OS: "linux", Arch: "amd64", Features: []string{"kvm"}}
	settleCapabilities(&fresh)
	if fresh.WindowsVMs == nil || *fresh.WindowsVMs {
		t.Error("a new machine got Windows VMs on")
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
