package coord

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
)

// mixedFleet is a fleet with a bit of everything: Linux with and without
// an NVIDIA card, a Mac with its VMs off, a Windows machine, one asleep that
// Takt wakes, one nobody uses for jobs and one switched off.
func mixedFleet() []model.Machine {
	off := false
	docker := func() *model.DockerEngine {
		return &model.DockerEngine{Platform: "linux/amd64", CPUs: 24, MemMB: 60000}
	}
	return []model.Machine{
		{Name: "tower", OS: "linux", Arch: "amd64", Online: true, Cores: 24, MemTotalMB: 61440, WindowsVMs: &off, Docker: docker(),
			Features: []string{"linux", "amd64", "kvm", "docker", "browser"}},
		{Name: "flow", OS: "linux", Arch: "amd64", Online: true, Cores: 12, MemTotalMB: 32768, Docker: &model.DockerEngine{Platform: "linux/amd64", GPU: true},
			GPUs:     []model.GPU{{Vendor: "nvidia", Model: "RTX 3090", Caps: []string{"cuda", "nvenc", "vulkan"}, MemMB: 24576}},
			Features: []string{"linux", "amd64", "docker", "cuda", "nvenc", "vulkan"}},
		{Name: "mini", OS: "darwin", Arch: "arm64", Online: true, Cores: 10, MemTotalMB: 16384, MacOSVMs: &off,
			Docker:   &model.DockerEngine{Platform: "linux/arm64", CPUs: 6, MemMB: 8192},
			GPUs:     []model.GPU{{Vendor: "apple", Model: "M4", Shared: true}},
			Features: []string{"darwin", "arm64", "linux-vm", "docker"}},
		{Name: "win", OS: "windows", Arch: "amd64", Online: true, Cores: 8, MemTotalMB: 16384,
			Features: []string{"windows", "amd64", "git"}},
		{Name: "ultrabook", OS: "linux", Arch: "amd64", AsleepSince: time.Now(), AutoSleep: true, Cores: 8, MemTotalMB: 16384, Docker: docker(),
			Power: &power.Info{Wakeable: true, CanSuspend: true}, Features: []string{"linux", "amd64", "docker"}},
		{Name: "laptop", OS: "linux", Arch: "amd64", Online: true, PausedSince: time.Now(), Cores: 16, MemTotalMB: 32768, Docker: docker(),
			Features: []string{"linux", "amd64", "docker", "browser"}},
		{Name: "old", OS: "linux", Arch: "arm64", Cores: 4, MemTotalMB: 8192, Docker: docker(),
			Features: []string{"linux", "arm64", "docker"}},
	}
}

func capNamed(t *testing.T, fc FleetCapabilities, name string) FleetCapability {
	t.Helper()
	if name == "any" {
		return fc.Any
	}
	for _, c := range fc.Capabilities {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no capability %q", name)
	return FleetCapability{}
}

func availableNames(c FleetCapability) string {
	var out []string
	for _, m := range c.Available {
		out = append(out, m.Machine)
	}
	return strings.Join(out, ",")
}

func routeOn(c FleetCapability, machine string) *CapabilityRoute {
	for _, r := range c.Possible {
		if r.Machine == machine {
			return &r
		}
	}
	return nil
}

func TestFleetCapabilitiesAcrossAMixedFleet(t *testing.T) {
	fc := Capabilities(mixedFleet())

	any := capNamed(t, fc, "any")
	if got := availableNames(any); got != "flow,mini,tower,ultrabook" {
		t.Errorf("plain jobs run on %q", got)
	}
	for _, m := range any.Available {
		if m.Machine == "ultrabook" && m.State != "asleep, Takt wakes it" {
			t.Errorf("ultrabook is asleep and wakeable: %q", m.State)
		}
	}
	if r := routeOn(any, "laptop"); r == nil || r.Reason != "jobs off" || !r.AskUser || r.Setting != "" ||
		!strings.HasPrefix(r.Command, "takt machine set laptop --jobs on") || !strings.Contains(r.Command, "Run jobs here") {
		t.Errorf("laptop: %+v", r)
	}
	if r := routeOn(any, "old"); r == nil || r.Reason != "offline: turn it on" || !r.AskUser {
		t.Errorf("old: %+v", r)
	}
	if routeOn(any, "win") != nil || strings.Contains(availableNames(any), "win") {
		t.Errorf("a Windows machine runs Windows jobs only: %+v", any)
	}
	if any.MaxCores != 24 || any.MaxGPUMemMB != 24576 {
		t.Errorf("plain jobs get at most %d cores, %d MB GPU", any.MaxCores, any.MaxGPUMemMB)
	}

	cuda := capNamed(t, fc, "cuda")
	if availableNames(cuda) != "flow" || len(cuda.Possible) != 0 || cuda.Unavailable != "" || cuda.MaxGPUMemMB != 24576 || cuda.MaxCores != 12 {
		t.Errorf("cuda: %+v", cuda)
	}
	if rocm := capNamed(t, fc, "rocm"); rocm.Unavailable != "no machine has an AMD GPU that ROCm supports" || len(rocm.Available)+len(rocm.Possible) != 0 {
		t.Errorf("rocm: %+v", rocm)
	}

	win := capNamed(t, fc, "windows")
	if availableNames(win) != "win" {
		t.Errorf("windows runs now on %q", availableNames(win))
	}
	if r := routeOn(win, "tower"); r == nil || r.Setting != "windows" || r.Command != "takt machine set tower --windows on" || r.Reason != "Windows VMs are off" || r.AskUser {
		t.Errorf("tower could run Windows VMs: %+v", r)
	}
	if routeOn(win, "flow") != nil {
		t.Error("flow has no KVM: it never runs Windows VMs")
	}

	for _, name := range []string{"darwin", "xcode", "metal"} {
		c := capNamed(t, fc, name)
		r := routeOn(c, "mini")
		if len(c.Available) != 0 || r == nil || r.Setting != "macos" || r.Command != "takt machine set mini --macos on" {
			t.Errorf("%s: %+v", name, c)
		}
	}
	// A container job's browser comes from its image, so every machine that
	// runs containers takes it; one on the host needs the machine's own.
	if b := capNamed(t, fc, "browser"); availableNames(b) != availableNames(any) || routeOn(b, "laptop") == nil ||
		strings.Join(b.OnHost, ",") != "laptop,tower" {
		t.Errorf("browser: %+v", b)
	}
	if arm := capNamed(t, fc, "arm64"); availableNames(arm) != "mini" || routeOn(arm, "old") == nil {
		t.Errorf("arm64: %+v", arm)
	}

	out := FormatCapabilities(fc)
	for _, want := range []string{
		"cuda           available: flow\n",
		"rocm           unavailable: no machine has an AMD GPU that ROCm supports\n",
		"possible:  tower: Windows VMs are off; run takt machine set tower --windows on\n",
		"possible:  laptop: jobs off; run takt machine set laptop --jobs on",
		"ultrabook (asleep, Takt wakes it)",
		"on host:   laptop, tower\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\u2014") {
		t.Error("no em dashes in what people read")
	}
}

// A machine that needs a fix someone runs, or is getting ready by itself,
// is possible too, and says which.
func TestFleetCapabilitiesSetupAndGettingReady(t *testing.T) {
	on := true
	ms := []model.Machine{
		{Name: "gpubox", OS: "linux", Arch: "amd64", Online: true, Docker: &model.DockerEngine{},
			GPUs:      []model.GPU{{Vendor: "nvidia", Model: "RTX 3090", Driver: "nvidia", MemMB: 24576}},
			Readiness: []model.ReadyItem{{What: "GPU", Detail: "Docker can't pass it", Fix: "sudo nvidia-ctk runtime configure --runtime=docker"}},
			Features:  []string{"linux", "amd64", "docker"}},
		{Name: "kvmhost", OS: "linux", Arch: "amd64", Online: true, WindowsVMs: &on, Docker: &model.DockerEngine{},
			Readiness: []model.ReadyItem{{What: "Windows image", Detail: "building", Percent: 34}},
			Features:  []string{"linux", "amd64", "kvm", "docker"}},
		{Name: "pc", OS: "windows", Arch: "amd64", Online: true, Features: []string{"windows", "amd64"},
			Readiness: []model.ReadyItem{{What: "Git", Detail: "missing", Fix: "winget install Git.Git", Blocking: true}}},
	}
	fc := Capabilities(ms)
	cuda := capNamed(t, fc, "cuda")
	if r := routeOn(cuda, "gpubox"); r == nil || !r.AskUser || r.Command != "sudo nvidia-ctk runtime configure --runtime=docker" || !strings.HasPrefix(r.Reason, "needs setup") {
		t.Errorf("gpubox: %+v", cuda)
	}
	win := capNamed(t, fc, "windows")
	if r := routeOn(win, "kvmhost"); r == nil || !r.Soon || r.Setting != "" || r.Reason != "its Windows image is getting ready (34%)" {
		t.Errorf("kvmhost: %+v", r)
	}
	if r := routeOn(win, "pc"); r == nil || !r.AskUser || r.Command != "winget install Git.Git" {
		t.Errorf("pc: %+v", r)
	}
}

// A Windows job that waits names the Windows PC that joined and what it
// needs first, before a Linux machine's Windows VMs setting: the PC is the
// one the person added for these jobs (seen: only the coordinator's
// setting was named, and the PC that had just joined wasn't).
func TestWindowsJobWaitNamesTheWindowsPCFirst(t *testing.T) {
	ms := []model.Machine{
		{Name: "box", OS: "linux", Arch: "amd64", Online: true, Docker: &model.DockerEngine{}, Features: []string{"linux", "amd64", "kvm", "docker"}},
		{Name: "pc", OS: "windows", Arch: "amd64", Online: true, Features: []string{"windows", "amd64"},
			Readiness: []model.ReadyItem{{What: "Git for Windows", Detail: "missing", Fix: "winget install Git.Git", Blocking: true}}},
	}
	why, ok := settingWait(ms, model.Job{}, model.Needs{Features: []string{"windows"}})
	want := "needs windows: pc needs setup: Git for Windows (winget install Git.Git) · Windows VMs are off on box (takt machine set box --windows on)"
	if !ok || why != want {
		t.Errorf("got %q, want %q", why, want)
	}
}

func TestRefuseImpossibleAtSubmit(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	rocm := model.Job{Command: "true", SnapshotRef: "x", Needs: model.Needs{Features: []string{"rocm"}}}
	// No machine yet, or one not probed yet: nothing to judge by, so
	// nothing is refused.
	if why := RefuseImpossible(nil, rocm); why != "" {
		t.Errorf("an empty fleet refuses nothing: %s", why)
	}
	if why := RefuseImpossible(append(mixedFleet(), model.Machine{Name: "new"}), rocm); why != "" {
		t.Errorf("a machine not probed yet may have anything: %s", why)
	}
	cases := map[string]string{
		"rocm":        "no machine can run a job that needs rocm: no machine has an AMD GPU that ROCm supports",
		"darwin,cuda": "no machine can run a job that needs darwin, cuda: no single machine has all of darwin, cuda",
		"sparc":       "no machine can run a job that needs sparc: no machine has sparc",
	}
	for feats, want := range cases {
		why := RefuseImpossible(mixedFleet(), model.Job{Command: "true", SnapshotRef: "x", Container: &model.Container{}, Needs: model.Needs{Features: strings.Split(feats, ",")}})
		if !strings.HasPrefix(why, want) || !strings.HasSuffix(why, "takt capabilities lists what the fleet can run") {
			t.Errorf("%s: %q", feats, why)
		}
	}

	// At submit, with the coordinator's own machine (this one, whatever
	// it has) beside the fleet.
	for _, m := range mixedFleet() {
		if err := c.store.UpsertMachine(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Submit(model.Job{Command: "true", SnapshotRef: "x", Container: &model.Container{}, Needs: model.Needs{Features: []string{"sparc"}}}); err == nil ||
		!strings.Contains(err.Error(), "no machine has sparc") {
		t.Errorf("sparc: %v", err)
	}
	// A setting away, or on a machine nobody uses now: it queues.
	for _, feats := range [][]string{{"darwin"}, {"windows"}, {"cuda"}, {"browser"}} {
		j := model.Job{Command: "true", SnapshotRef: "x", Needs: model.Needs{Features: feats}}
		if feats[0] == "cuda" || feats[0] == "browser" {
			j.Container = &model.Container{}
		}
		if _, err := c.Submit(j); err != nil {
			t.Errorf("%v: %v", feats, err)
		}
	}
	// --here runs only where it was sent from, so asking that machine for
	// something it lacks is refused at once.
	_ = c.store.UpsertMachine(model.Machine{Name: "workstation", Coordinator: true, Online: true, OS: "linux", Features: []string{"linux", "amd64"}})
	if _, err := c.Submit(model.Job{Command: "true", Here: true, Needs: model.Needs{Features: []string{"sparc"}}}); err == nil || !strings.Contains(err.Error(), "doesn't have sparc") {
		t.Errorf("--here asking for sparc: %v", err)
	}
}

// In a fleet of one Mac that can't run VMs (itself a VM, with no nested
// virtualization), a container job waited 45 minutes, and a job sent to it
// with --machine waited too. Both are refused at submit with the way out.
// A fleet with any other machine that may run it, even one offline or not
// probed yet, still queues it; so does --here.
func TestRefuseAJobNoMachineCanEverRun(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	vmMac := model.Machine{Name: "mac-vm", Coordinator: true, Online: true, OS: "darwin", Arch: "arm64", Features: []string{"darwin", "arm64"},
		Readiness: []model.ReadyItem{{What: model.VMsUnsupportedWhat, Info: true,
			Detail: "it is itself a virtual machine, and its host gives it no nested virtualization, so it runs no container or macOS jobs, only --here jobs"}}}
	if err := c.store.UpsertMachine(vmMac); err != nil {
		t.Fatal(err)
	}
	container := model.Job{Command: "true", SnapshotRef: "x", Container: &model.Container{Source: ".devcontainer"}}
	_, err = c.Submit(container)
	if err == nil || !strings.Contains(err.Error(), "no machine can ever run this job: mac-vm can't run VMs (it is itself a virtual machine, and its host gives it no nested virtualization)") ||
		!strings.Contains(err.Error(), "--here") || !strings.Contains(err.Error(), "takt join") {
		t.Fatalf("a one-Mac fleet that can't run VMs: %v", err)
	}
	pinned := container
	pinned.PinMachine = "mac-vm"
	if _, err := c.Submit(pinned); err == nil || !strings.Contains(err.Error(), "mac-vm can't run VMs") || !strings.Contains(err.Error(), "leave --machine out") {
		t.Fatalf("--machine mac-vm: %v", err)
	}
	if _, err := c.Submit(model.Job{Command: "true", Here: true, Submitter: "mac-vm"}); err != nil {
		t.Fatalf("--here on it: %v", err)
	}

	// A Linux machine that is offline now may run it later: it queues.
	linux := model.Machine{Name: "linux-box", OS: "linux", Arch: "amd64", Features: []string{"linux", "amd64", "docker"}, Docker: &model.DockerEngine{Platform: "linux/amd64"}}
	if err := c.store.UpsertMachine(linux); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Submit(container); err != nil {
		t.Fatalf("with a Linux machine, offline: %v", err)
	}
	// Still, --machine mac-vm can never run there.
	if _, err := c.Submit(pinned); err == nil {
		t.Fatal("--machine mac-vm with a Linux machine beside it was queued")
	}
	// A machine not probed yet may run anything.
	if why := refuseNeverRuns([]model.Machine{vmMac, {Name: "new"}}, container); why != "" {
		t.Fatalf("beside a machine not probed yet: %s", why)
	}
	// A Mac that can run VMs, getting its Linux VM ready, runs it later.
	ready := vmMac
	ready.Readiness = []model.ReadyItem{{What: "Linux VM image", Detail: "downloading", Blocking: true, Percent: 10}}
	if why := refuseNeverRuns([]model.Machine{ready}, container); why != "" {
		t.Fatalf("a Mac getting ready: %s", why)
	}
}

// A job a setting would let run waits saying which setting, on which machine.
func TestWaitReasonNamesTheSetting(t *testing.T) {
	var ms []model.MachineStatus
	for _, m := range mixedFleet() {
		if m.Name != "win" {
			ms = append(ms, model.MachineStatus{Machine: m})
		}
	}
	j := model.Job{Command: "xcodebuild", SnapshotRef: "x", Needs: model.Needs{Features: []string{"darwin"}}}
	why := explainWaitReason(j, ms, nil, "", nil, false, time.Now())
	if why != "needs darwin: macOS VMs are off on mini (takt machine set mini --macos on)" {
		t.Errorf("darwin waits: %q", why)
	}
	j.Needs.Features = []string{"windows"}
	why = explainWaitReason(j, ms, nil, "", nil, false, time.Now())
	if why != "needs windows: Windows VMs are off on tower (takt machine set tower --windows on)" {
		t.Errorf("windows waits: %q", why)
	}
}

// A setting an agent changes through MCP is logged with its session, like
// the dashboard's.
func TestSettingFromMCPIsLogged(t *testing.T) {
	c, _ := capFleet(t)
	srv := httptest.NewServer(c.routes())
	t.Cleanup(srv.Close)
	box := stderrOf(t, func() {
		resp, err := http.Post(srv.URL+"/machines/box/settings", "application/json", strings.NewReader(`{"windows_vms": false, "mcp": "claude-code in takt\n"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	})
	if !strings.Contains(box, "takt: Windows VMs off for box, from MCP (claude-code in takt)\n") {
		t.Errorf("log: %q", box)
	}
	cli := stderrOf(t, func() {
		resp, err := http.Post(srv.URL+"/machines/box/settings", "application/json", strings.NewReader(`{"windows_vms": true}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	})
	if !strings.Contains(cli, "from the CLI or MCP") {
		t.Errorf("without a session: %q", cli)
	}
	// The capabilities route serves the same JSON the CLI prints.
	resp, err := http.Get(srv.URL + "/capabilities")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var fc FleetCapabilities
	if err := json.NewDecoder(resp.Body).Decode(&fc); err != nil {
		t.Fatal(err)
	}
	if fc.Any.Name != "any" || len(fc.Capabilities) != len(fleetFeatures) {
		t.Errorf("capabilities: %+v", fc)
	}
}

// A --here job runs only where it was sent from: one asking for something
// that machine lacks is refused at once, not queued forever.
func TestHereJobAskingForWhatItsMachineLacksIsRefused(t *testing.T) {
	ms := []model.Machine{
		{Name: "workstation", Coordinator: true, Online: true, Features: []string{"linux", "amd64", "docker"}},
		{Name: "winbox", Online: true, Features: []string{"windows", "amd64", "powershell"}},
	}
	here := model.Job{Here: true, Needs: model.Needs{Features: []string{"powershell", "on:workstation"}}}
	if why := RefuseImpossible(ms, here); !strings.Contains(why, "doesn't have powershell") {
		t.Fatalf("refusal %q", why)
	}
	ok := model.Job{Here: true, Needs: model.Needs{Features: []string{"docker", "on:workstation"}}}
	if why := RefuseImpossible(ms, ok); why != "" {
		t.Fatalf("a --here job its machine can run was refused: %q", why)
	}
}

// A fix that is something to do, not a command, isn't put after "run":
// takt capabilities said "run restart Windows" while WSL waited for the
// restart setup asked for.
func TestCapabilityFixWords(t *testing.T) {
	for cmd, want := range map[string]string{
		"restart Windows": "restart Windows",
		"turn virtualization (Intel VT-x or AMD-V/SVM) on in the firmware settings": "turn virtualization (Intel VT-x or AMD-V/SVM) on in the firmware settings",
		"takt machine set tower --windows on":                                       "run takt machine set tower --windows on",
		"wsl --update (in PowerShell as administrator, once)":                       "run wsl --update (in PowerShell as administrator, once)",
	} {
		if got := runWords(cmd); got != want {
			t.Errorf("%q: %q", cmd, got)
		}
	}
}
