package sched

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"takt.now/takt/internal/model"
)

const (
	DefaultMemHeadroomMB = 2048 // Keep 2 GB real MemAvailable floor for OS/desktop/agents.
	MaxMemPSI            = 10.0 // Linux PSI some avg10 threshold.
)

// Snapshot is the immutable state evaluated by the pure scheduler.
type Snapshot struct {
	Now      time.Time
	Machines []model.Machine
	Running  []model.Job
	Queued   []model.Job
	History  map[string]model.HistoryStats
	// WakeGaveUp names asleep machines Takt has been waking for longer than
	// the wake deadline: jobs stop waiting for them and overcommit instead.
	WakeGaveUp map[string]bool
	// WarmImages maps a registry repository to the machines that hold its
	// newest build (model.Job.BuiltImageRepo), from the images table.
	WarmImages map[string]map[string]bool
}

type ActionKind string

const (
	ActionStart ActionKind = "start"
	// ActionWait holds a job for a machine Takt wakes, because the only
	// awake machine it fits on would have to overcommit its cores.
	ActionWait   ActionKind = "wait"
	ActionCancel ActionKind = "cancel"
)

type Action struct {
	Kind         ActionKind
	JobID        string
	Machine      string
	GrantedCores int // Elastic core grant (<= asked cores); 0 means EffectiveNeeds.Cores
	ClampMemMB   int // Set when the job asked more memory than any eligible machine can give
	ClampNote    string
	Reason       string
}

// InDockerVM reports a container job on a machine whose Docker runs in a VM:
// a Mac's Linux VM, or a Windows machine's WSL 2 distro.
func InDockerVM(m model.Machine, j model.Job) bool {
	return j.Container != nil && (m.OS == "darwin" || NativeWindows(m)) && m.Docker != nil
}

// DefaultMemMB sizes a job that asked for nothing and has no history; MinLearnedMemMB
// is the least a learned size goes to, so a run of tiny jobs never strands a real one.
const (
	DefaultMemMB    = 2048
	MinLearnedMemMB = 1024
)

// fitsDocker checks a container job against the machine's Docker engine,
// which on macOS is a VM smaller than the machine.
func fitsDocker(m model.Machine, j model.Job, n model.Needs) bool {
	if j.Container == nil {
		return true
	}
	if m.Docker == nil {
		return false
	}
	// A devcontainer's hostRequirements.gpu means cuda: Docker's NVIDIA
	// runtime alone isn't enough (it outlives a card that moved away).
	if j.Container.GPU && !m.HasFeature("cuda") {
		return false
	}
	if len(j.Container.Compose) > 0 && !m.Docker.Compose {
		return false
	}
	minCores := (n.Cores + 1) / 2
	if m.Docker.CPUs > 0 && m.Docker.CPUs < minCores {
		return false
	}
	if m.Docker.MemMB > 0 && m.Docker.MemMB < n.MemMB {
		return false
	}
	return true
}

// dockerTooSmall says which of the Docker engine's limits a container job
// exceeds. Only a Docker that runs in a VM (macOS) is called a VM: on Linux the
// engine is the host itself, so the limit is the machine's.
func dockerTooSmall(m model.Machine, j model.Job, n model.Needs) Refusal {
	engine := "Docker"
	if InDockerVM(m, j) {
		engine = "Linux VM"
	}
	minCores := (n.Cores + 1) / 2
	if m.Docker.CPUs > 0 && m.Docker.CPUs < minCores {
		return Refusal{State: fmt.Sprintf("%s has %d cores", engine, m.Docker.CPUs), Need: fmt.Sprintf("%d", minCores)}
	}
	return Refusal{State: fmt.Sprintf("%s has %s memory", engine, fmtGB(m.Docker.MemMB)), Need: fmtGB(n.MemMB)}
}

// fmtOf words what is left of a total: "0 of 8 GB", "4 GB of 32 GB".
func fmtOf(free, total int) string {
	if free <= 0 {
		return "0 of " + fmtGB(total)
	}
	return fmtGB(free) + " of " + fmtGB(total)
}

// fmtGB writes megabytes as gigabytes for people: "31 GB", "1.5 GB", "512 MB".
func fmtGB(mb int) string {
	switch {
	case mb < 1024:
		return fmt.Sprintf("%d MB", mb)
	case mb < 10*1024 && mb%1024 != 0:
		return fmt.Sprintf("%.1f GB", float64(mb)/1024)
	default:
		return fmt.Sprintf("%.0f GB", float64(mb)/1024)
	}
}

// InteractiveMemMB is the memory Takt keeps unbooked, and free, on a machine
// in Interactive mode, for the person using it.
const InteractiveMemMB = 4096

// InteractiveCores is how many of m's cores Takt keeps unbooked for the person
// using it in Interactive mode: 2, or 1 on a machine with 4 cores or fewer, and
// never all of them.
func InteractiveCores(m model.Machine) int {
	if !m.InteractiveMode() {
		return 0
	}
	c := m.EffectiveCores()
	r := 2
	if c <= 4 {
		r = 1
	}
	if r >= c {
		r = c - 1
	}
	return max(r, 0)
}

// InteractiveMem is the memory Takt keeps unbooked on m for its person, or 0.
func InteractiveMem(m model.Machine) int {
	if !m.InteractiveMode() {
		return 0
	}
	return InteractiveMemMB
}

// bookableCores are the cores jobs may reserve on m: all of them, less what
// Interactive mode keeps for the person at it.
func bookableCores(m model.Machine) int {
	return m.EffectiveCores() - InteractiveCores(m)
}

// bookableMemMB is the memory jobs may reserve on m, less Interactive mode's.
func bookableMemMB(m model.Machine) int {
	return m.MemTotalMB - InteractiveMem(m)
}

func memHeadroomMB(m model.Machine) int {
	if m.InteractiveMode() {
		// Interactive mode keeps this much really free, not only unbooked.
		return InteractiveMemMB
	}
	// macOS probeMemory() already reserves 1.5 GB desktop floor + active agent RSS;
	// keep only a small 512 MB buffer here so we don't double-count the desktop reserve.
	if m.OS == "darwin" {
		return 512
	}
	if m.MemTotalMB > 0 {
		prop := m.MemTotalMB / 20 // 5% of total RAM
		if prop < 512 {
			prop = 512
		}
		if prop > DefaultMemHeadroomMB {
			prop = DefaultMemHeadroomMB
		}
		return prop
	}
	return DefaultMemHeadroomMB
}

type usage struct {
	cores     int
	memMB     int
	vmMemMB   int // reserved by container jobs in a Docker VM (macOS)
	gpuMemMB  int
	jobs      int
	macJobs   int // jobs in macOS VMs (Apple allows two)
	winJobs   int // jobs in Windows VMs
	exclusive bool
	// freshCores were placed in this planning round, after the machine's
	// last CPU reading, so that reading doesn't show them yet.
	freshCores int
}

// MachineUsage summarizes live reserved resources on a machine for ExplainRefusal.
type MachineUsage struct {
	Cores     int
	MemMB     int
	VMMemMB   int // reserved by container jobs in the machine's Docker VM
	GPUMemMB  int
	Jobs      int
	MacJobs   int // jobs in macOS VMs on a Mac
	WinJobs   int // jobs in Windows VMs
	Exclusive bool
}

// SinceClock writes when something happened for "since ...": the time
// today, and the day as well when it was earlier.
func SinceClock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	y, mo, d := now.Date()
	today := time.Date(y, mo, d, 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today):
		return t.Format("15:04")
	case !t.Before(today.AddDate(0, 0, -1)):
		return "yesterday " + t.Format("15:04")
	default:
		return t.Format("2 Jan 15:04")
	}
}

// Refusal is why a job can't start on a machine right now, in parts the
// dashboard and the wait reason compose: State is what the machine is like
// ("0 of 24 cores free"), Need what the job asks of it ("6"), and Busy says
// the machine only lacks room at the moment, so it can take the job later.
type Refusal struct {
	State string
	Need  string
	Busy  bool
}

// String words the refusal on its own: "0 of 24 cores free, needs 6".
func (r Refusal) String() string {
	if r.Need == "" {
		return r.State
	}
	return r.State + ", needs " + r.Need
}

// ExplainRefusal returns the exact admission check that prevented j from starting on m right now,
// or "" if j fits on m. Mirrors MachineFitsStatic and MachineFitsNow.
func ExplainRefusal(m model.Machine, u MachineUsage, j model.Job, n model.Needs, now time.Time) string {
	return Refuse(m, u, j, n, now).String()
}

// Refuse is ExplainRefusal in parts; the zero Refusal means j fits on m.
func Refuse(m model.Machine, u MachineUsage, j model.Job, n model.Needs, now time.Time) Refusal {
	if m.Paused() {
		return Refusal{State: "stopped since " + SinceClock(m.PausedSince, now) + "; it runs jobs once someone uses it again"}
	}
	if m.EphemeralJob != "" {
		return Refusal{State: "a Windows job's own VM"}
	}
	if m.Asleep() {
		return Refusal{State: "asleep since " + m.AsleepSince.Local().Format("15:04") + "; Takt wakes it when work needs it", Busy: true}
	}
	if WaitsForVMs(m) && !j.Here {
		return Refusal{State: "a stock Mac; it runs jobs once macOS jobs run in Tart VMs"}
	}
	if !m.Online {
		return Refusal{State: "offline"}
	}
	if !m.CooldownUntil.IsZero() && now.Before(m.CooldownUntil) {
		rem := int(m.CooldownUntil.Sub(now).Seconds())
		if rem < 1 {
			rem = 1
		}
		if m.ConsecInfra >= 2 {
			return Refusal{State: fmt.Sprintf("resting %ds after %d machine failures in a row", rem, m.ConsecInfra), Busy: true}
		}
		return Refusal{State: fmt.Sprintf("resting %ds after a machine failure", rem), Busy: true}
	}
	if j.Priority < m.Constraints.MinPriority {
		return Refusal{State: fmt.Sprintf("priority %s < min %s", j.Priority.String(), m.Constraints.MinPriority.String())}
	}
	if triedRecently(j, m, now) {
		return Refusal{State: "already tried after infra failure"}
	}
	if !j.Here && j.SnapshotRef == "" && j.WorkDir != "" && m.SSHHost != "local" && m.Name != "local" {
		return Refusal{State: "no git snapshot (local checkout only)"}
	}
	for _, req := range n.Features {
		if req == WindowsNative {
			continue // a placement rule, not a feature (windowsPlacementRefusal)
		}
		if !m.HasFeature(req) {
			if why := GPUCapMissing(m, req); why != "" {
				return Refusal{State: "needs " + model.GPUCapability(req) + ": " + why}
			}
			return Refusal{State: "missing feature " + req}
		}
		for _, denied := range m.Constraints.DenyFeatures {
			if denied == req {
				return Refusal{State: "denies feature " + req}
			}
		}
	}
	if !fitsDocker(m, j, n) {
		switch {
		case m.Docker == nil && NativeWindows(m):
			return Refusal{State: "a Windows machine runs container jobs only in its Linux VM (WSL 2), which is off or not ready"}
		case m.Docker == nil:
			return Refusal{State: "no Docker daemon"}
		case j.Container.GPU && !m.HasFeature("cuda"):
			if why := GPUCapMissing(m, "cuda"); why != "" {
				return Refusal{State: "needs cuda: " + why}
			}
			return Refusal{State: "needs cuda: no NVIDIA GPU here"}
		case len(j.Container.Compose) > 0 && !m.Docker.Compose:
			return Refusal{State: "no docker compose for sidecars"}
		default:
			return dockerTooSmall(m, j, n)
		}
	}
	if takesOnlyMacJobs(m) && !j.Here && j.Container == nil && !asksForMac(n) {
		return Refusal{State: "a Mac runs only macOS jobs and container jobs (in its Linux VM)"}
	}
	if takesOnlyMacJobs(m) && !j.Here && j.Container == nil && !m.HasFeature("macos-vm") {
		return Refusal{State: "its macOS image is still downloading", Busy: true}
	}
	if takesOnlyMacJobs(m) && isMacVMJob(j) && u.MacJobs >= MaxMacVMs {
		return Refusal{State: "runs two macOS VMs already, the most Apple allows", Busy: true}
	}
	if IsWindowsVMJob(j) && !m.HasFeature("windows-vm") && !NativeWindows(m) {
		return Refusal{State: "runs no Windows VMs"}
	}
	if why := nativeWindowsRefusal(m, j); why != "" {
		return Refusal{State: why}
	}
	if why := windowsPlacementRefusal(m, j); why != "" {
		return Refusal{State: why}
	}
	if InWindowsVM(m, j) && u.WinJobs >= MaxWindowsVMs {
		return Refusal{State: fmt.Sprintf("runs %d Windows VMs already, the most Takt runs on one machine", MaxWindowsVMs), Busy: true}
	}
	minElasticCores := (n.Cores + 1) / 2
	if minElasticCores < 1 {
		minElasticCores = 1
	}
	if bookableCores(m) < minElasticCores {
		if d := InteractiveCores(m); d > 0 {
			return Refusal{State: fmt.Sprintf("has %d cores and keeps %d for interactive use", m.EffectiveCores(), d), Need: fmt.Sprintf("%d", n.Cores)}
		}
		return Refusal{State: fmt.Sprintf("has %d cores", m.EffectiveCores()), Need: fmt.Sprintf("%d", n.Cores)}
	}
	if m.MemTotalMB > 0 && bookableMemMB(m) < n.MemMB {
		if d := InteractiveMem(m); d > 0 {
			return Refusal{State: fmt.Sprintf("has %s memory and keeps %s for interactive use", fmtGB(m.MemTotalMB), fmtGB(d)), Need: fmtGB(n.MemMB)}
		}
		return Refusal{State: fmt.Sprintf("has %s memory in all", fmtGB(m.MemTotalMB)), Need: fmtGB(n.MemMB)}
	}
	if n.GPUMemMB > 0 && m.TotalGPUMemMB(n.Features...) < n.GPUMemMB {
		return Refusal{State: fmt.Sprintf("has %s GPU memory in all", fmtGB(m.TotalGPUMemMB(n.Features...))), Need: fmtGB(n.GPUMemMB)}
	}
	if u.Exclusive {
		return Refusal{State: "exclusive job running", Busy: true}
	}
	if n.Exclusive && u.Jobs > 0 {
		return Refusal{State: "waiting for idle machine (exclusive)", Busy: true}
	}
	if elastic := (model.Needs{Cores: minElasticCores}); !coresFit(m, usage{cores: u.Cores}, elastic) {
		free := max(bookableCores(m)-u.Cores, 0)
		busy := ""
		if free > 0 && m.CPUUsePct > 0 {
			// Free cores it won't use: the CPU is what is busy. With none
			// free, the reservations say it all.
			busy = fmt.Sprintf(" and CPU %.0f%% busy", m.CPUUsePct)
		}
		if d := InteractiveCores(m); d > 0 {
			busy += fmt.Sprintf(", %d more kept for interactive use", d)
		}
		return Refusal{State: fmt.Sprintf("%d of %d cores free%s", free, m.EffectiveCores(), busy), Need: fmt.Sprintf("%d", minElasticCores), Busy: true}
	}
	if free := bookableMemMB(m) - u.MemMB; m.MemTotalMB > 0 && free < n.MemMB {
		have := fmtOf(free, m.MemTotalMB)
		if free > 0 && fmtGB(free) == fmtGB(n.MemMB) {
			// "16 GB free, needs 16 GB" reads as if it fits: show the
			// fraction that's missing.
			have = fmt.Sprintf("%.1f GB of %s", float64(free)/1024, fmtGB(m.MemTotalMB))
		}
		if d := InteractiveMem(m); d > 0 {
			return Refusal{State: have + " memory unreserved, " + fmtGB(d) + " more kept for interactive use", Need: fmtGB(n.MemMB), Busy: true}
		}
		return Refusal{State: have + " memory unreserved", Need: fmtGB(n.MemMB), Busy: true}
	}
	headroom := memHeadroomMB(m)
	if InDockerVM(m, j) {
		if m.Docker.MemMB > 0 && m.Docker.MemMB-u.VMMemMB < n.MemMB {
			return Refusal{State: "Linux VM has " + fmtOf(m.Docker.MemMB-u.VMMemMB, m.Docker.MemMB) + " memory free", Need: fmtGB(n.MemMB), Busy: true}
		}
	} else if m.MemAvailMB > 0 && m.MemAvailMB < n.MemMB+headroom {
		kept := " kept for the system"
		if m.InteractiveMode() {
			kept = " kept for interactive use"
		}
		return Refusal{State: fmtGB(m.MemAvailMB) + " memory free right now", Need: fmtGB(n.MemMB) + " plus " + fmtGB(headroom) + kept, Busy: true}
	}
	if m.MemPSI >= MaxMemPSI {
		return Refusal{State: fmt.Sprintf("memory pressure %.0f%%", m.MemPSI), Busy: true}
	}
	if n.GPUMemMB > 0 && m.TotalGPUMemMB(n.Features...)-u.GPUMemMB < n.GPUMemMB {
		return Refusal{State: "GPU VRAM full", Busy: true}
	}
	return Refusal{}
}

// EffectiveNeeds combines declared needs with learned peak RAM from history.
// LearnedNeeds aggregates measured p95 RAM + CPU history for (project, kind) across machines.
func LearnedNeeds(j model.Job, history map[string]model.HistoryStats) (learnedMemMB, learnedCores, samples, maxMemMB int) {
	if j.Kind == "" || len(history) == 0 {
		return 0, 0, 0, 0
	}
	var p95Mem int
	var p95AvgCores float64
	for _, h := range history {
		if h.Kind != j.Kind {
			continue
		}
		if j.Project != "" && h.Project != "" && h.Project != j.Project {
			continue
		}
		samples += h.SizeRuns
		if h.PeakMemMB > maxMemMB {
			maxMemMB = h.PeakMemMB
		}
		m := h.P95MemMB
		if m <= 0 {
			m = h.PeakMemMB
		}
		if m > p95Mem {
			p95Mem = m
		}
		if h.P95AvgCores > p95AvgCores {
			p95AvgCores = h.P95AvgCores
		}
	}
	baseMem := p95Mem
	if maxMemMB > baseMem {
		baseMem = maxMemMB
	}
	if baseMem > 0 {
		// Never shrink below observed peak + 25% margin, rounded up to nearest 512 MB (min 512 MB).
		withMargin := int(float64(baseMem)*1.25) + 511
		learnedMemMB = (withMargin / 512) * 512
		if learnedMemMB < MinLearnedMemMB {
			learnedMemMB = MinLearnedMemMB
		}
	}
	if p95AvgCores > 0 {
		// Cores are a weight, not a cap: a burst above this slows neighbours
		// for a moment and kills nothing, so reserve the average plus 25%.
		learnedCores = int(p95AvgCores*1.25 + 0.99)
		if learnedCores < 1 {
			learnedCores = 1
		}
	}
	return learnedMemMB, learnedCores, samples, maxMemMB
}

// EffectiveNeeds returns the admission sizing for j:
//   - When --mem or --cores are omitted (<= 0), sizes from history (p95 + margin) or DefaultMemMB (2 GB) / 1 core.
//   - When history has >= 3 runs and measured peak is well below an over-asked --mem, admission reserves
//     the learned memory so idle RAM gets used (while the worker cgroup cap keeps max(asked, learned)).
//   - When history shows a higher peak than asked, bumps admission RAM up so we don't OOM.
func EffectiveNeeds(j model.Job, history map[string]model.HistoryStats) model.Needs {
	n := j.Needs
	learnedMem, learnedCores, samples, maxMem := LearnedNeeds(j, history)
	if n.Cores <= 0 {
		if learnedCores > 0 {
			n.Cores = learnedCores
		} else {
			n.Cores = 1
		}
	} else if learnedCores > 0 && ((samples >= 1 && n.Cores > learnedCores*2) || (samples >= 3 && learnedCores < n.Cores)) {
		n.Cores = learnedCores
	} else if learnedCores > n.Cores && samples >= 1 {
		// CPU is a weight, not a cap, so a job can use more than it asked:
		// reserve what it really uses, or the machine is overcommitted unseen.
		n.Cores = learnedCores
	}
	if n.MemMB <= 0 {
		if learnedMem > 0 {
			n.MemMB = learnedMem
		} else {
			n.MemMB = DefaultMemMB
		}
	} else if learnedMem > 0 && ((samples >= 1 && n.MemMB > learnedMem*2) || (samples >= 3 && learnedMem < n.MemMB)) {
		// Use learned size for admission when ask exceeds learned p95 by >2x (or >=3 runs)
		// so blanket over-asks don't strand free RAM; worker cgroup cap stays at the asked limit.
		n.MemMB = learnedMem
	} else if maxMem > n.MemMB {
		n.MemMB = maxMem
	}
	// A Windows VM holds the memory it is started with, which is what the
	// job asked and at least what Windows 11 needs; history can't size it
	// (the worker measures the job's runner, not the VM, so it learns next
	// to nothing).
	if IsWindowsVMJob(j) {
		n.MemMB = max(j.Needs.MemMB, MinWindowsVMMemMB)
		n.Cores = max(n.Cores, MinWindowsVMCores)
	}
	// Sidecars run beside the job and count toward what it holds.
	if side := SidecarMemMB(j, history); side > 0 {
		n.SidecarMemMB = side
		n.MemMB += side
	}
	if j.MemClampMB > 0 && n.MemMB > j.MemClampMB {
		n.MemMB = j.MemClampMB
		if n.SidecarMemMB > n.MemMB/2 {
			n.SidecarMemMB = n.MemMB / 2
		}
	}
	return n
}

// OverAskHint returns a plain-English suggestion when a job asks far more RAM than history shows.
func OverAskHint(j model.Job, history map[string]model.HistoryStats) string {
	if j.Needs.MemMB <= 0 || IsWindowsVMJob(j) { // a VM's use isn't measured
		return ""
	}
	learnedMem, _, samples, maxMem := LearnedNeeds(j, history)
	if samples < 3 || maxMem <= 0 || learnedMem <= 0 {
		return ""
	}
	if j.Needs.MemMB >= maxMem*2 && (j.Needs.MemMB-learnedMem) >= 2048 {
		suggestG := (learnedMem + 1023) / 1024
		if suggestG < 1 {
			suggestG = 1
		}
		return fmt.Sprintf("this job peaked at %.1fG over the last %d runs; ask --mem %dG (or omit --mem to auto-size)", float64(maxMem)/1024.0, samples, suggestG)
	}
	return ""
}

// MachineFitsStatic checks constraints that do not depend on currently running jobs.
func MachineFitsStatic(m model.Machine, j model.Job, n model.Needs, now time.Time) bool {
	if !m.Online || m.Asleep() || m.Paused() || m.EphemeralJob != "" {
		return false // a Windows job's VM runs its own job only, never one placed there
	}
	if !m.CooldownUntil.IsZero() && now.Before(m.CooldownUntil) {
		return false
	}
	if j.Priority < m.Constraints.MinPriority {
		return false
	}
	if triedRecently(j, m, now) {
		return false
	}
	// A --here job runs in place on the machine it names (its submitter's),
	// which may be any machine: placement pins it there.
	if !j.Here && j.SnapshotRef == "" && j.WorkDir != "" && m.SSHHost != "local" && m.Name != "local" {
		return false
	}
	if !RunsKind(m, j, n) || nativeWindowsRefusal(m, j) != "" {
		return false
	}
	if !fitsDocker(m, j, n) {
		return false
	}
	minElasticCores := (n.Cores + 1) / 2
	if minElasticCores < 1 {
		minElasticCores = 1
	}
	if bookableCores(m) < minElasticCores {
		return false
	}
	if m.MemTotalMB > 0 && bookableMemMB(m) < n.MemMB {
		return false
	}
	if n.GPUMemMB > 0 && m.TotalGPUMemMB(n.Features...) < n.GPUMemMB {
		return false
	}
	return true
}

// RunsKind says whether m runs the kind of work j is, with needs n,
// whatever it is doing now and however busy it is: its features, OS and
// VMs. Fleet capabilities ask it of each machine as it is and as it would
// be after a setting change. A Windows machine without Git for Windows
// runs Windows jobs once someone installs it (nativeWindowsRefusal).
func RunsKind(m model.Machine, j model.Job, n model.Needs) bool {
	if m.EphemeralJob != "" {
		return false // a Windows job's VM runs its own job only
	}
	if WaitsForVMs(m) && !j.Here {
		return false
	}
	if takesOnlyMacJobs(m) && !j.Here && j.Container == nil && (!asksForMac(n) || !m.HasFeature("macos-vm")) {
		return false // host work stays off a Mac; macOS jobs need its macOS image
	}
	if !featuresFit(m, n) {
		return false
	}
	if IsWindowsVMJob(j) && !m.HasFeature("windows-vm") && !NativeWindows(m) {
		return false // a Windows job's own VM takes no other job
	}
	if NativeWindows(m) && !j.Here && !IsWindowsVMJob(j) && j.Container == nil {
		return false // a Windows machine runs Windows jobs, and container jobs in its Linux VM
	}
	if NativeWindows(m) && j.Container == nil && slices.Contains(n.Features, "linux") {
		return false // its Linux is the VM containers run in, never the machine itself
	}
	if NativeWindows(m) && wslGPUJob(j, n) {
		return false // its GPUs are Windows', not its Linux VM's
	}
	if windowsPlacementRefusal(m, j) != "" {
		return false // a declared project's jobs in VMs, windows-native on Windows machines
	}
	if j.Container != nil && (m.Docker == nil || (j.Container.GPU && !m.HasFeature("cuda"))) {
		return false
	}
	return true
}

// TriedAvoidFor is how long a job keeps off a machine an attempt of it
// failed on for the machine's sake: long enough for another machine to
// take it, never so long that it waits for good while that machine idles.
const TriedAvoidFor = 10 * time.Minute

// triedRecently says whether j failed on m less than TriedAvoidFor ago.
func triedRecently(j model.Job, m model.Machine, now time.Time) bool {
	if j.TriedAt.IsZero() || now.Sub(j.TriedAt) >= TriedAvoidFor {
		return false
	}
	for _, tried := range j.TriedMachines {
		if tried == m.Name {
			return true
		}
	}
	return false
}

// WaitsForVMs says whether m is a Mac joined the v2 way, which stays stock
// (no Homebrew, Docker or Xcode) and runs jobs only in Tart VMs. Until that
// runner exists it takes no jobs: host jobs placed there failed for want of
// the tools a host-prepared Mac had.
func WaitsForVMs(m model.Machine) bool {
	return m.Link && m.OS == "darwin" && !m.HasFeature("macos-vm") && m.Docker == nil
}

// macVMFeatures are needs a Mac running jobs in Tart VMs meets inside the
// VM (the image has Xcode and its simulators), not on its stock host.
var macVMFeatures = map[string]bool{"darwin": true, "macos": true, "xcode": true, "ios-simulator": true, "metal": true}

// takesOnlyMacJobs says whether m is a Mac that runs jobs only in VMs:
// macOS jobs each in a fresh macOS VM, container jobs in its Linux VM that
// starts on demand. Nothing runs on its stock host.
func takesOnlyMacJobs(m model.Machine) bool {
	return m.Link && m.OS == "darwin" && (m.HasFeature("macos-vm") || m.Docker != nil)
}

// isMacVMJob says whether j would run in a macOS VM on a Mac (not in its
// Linux VM): Apple's two-VM limit counts these.
func isMacVMJob(j model.Job) bool {
	return j.Container == nil && !j.Here // a --here job runs on the Mac itself
}

func asksForMac(n model.Needs) bool {
	for _, f := range n.Features {
		if macVMFeatures[f] {
			return true
		}
	}
	return false
}

// featuresFit says whether m has every feature n needs and refuses none of them.
func featuresFit(m model.Machine, n model.Needs) bool {
	for _, req := range n.Features {
		if req == WindowsNative {
			continue // a placement rule, not a feature (windowsPlacementRefusal)
		}
		if takesOnlyMacJobs(m) && macVMFeatures[req] {
			if (req == "xcode" || req == "ios-simulator") && !m.HasFeature("macos-vm-xcode") {
				return false // only the base image is here so far
			}
			continue
		}
		if !m.HasFeature(req) {
			return false
		}
		for _, denied := range m.Constraints.DenyFeatures {
			if denied == req {
				return false
			}
		}
	}
	return true
}

// MaxMacVMs is how many macOS VMs one Mac may run at once.
const MaxMacVMs = 2

// MaxWindowsVMs is how many Windows VMs one KVM host runs at once, and a
// Windows VM's least memory and cores (Windows 11's minimum).
const (
	MaxWindowsVMs     = 2
	MinWindowsVMMemMB = 4096
	MinWindowsVMCores = 2
)

// IsWindowsVMJob says whether j is a Windows job: it asks for windows and
// ships its checkout (a --here job runs on its machine). It runs natively
// on a Windows machine that joined the fleet, else in a fresh VM on a KVM
// host (InWindowsVM).
func IsWindowsVMJob(j model.Job) bool {
	if j.Here || j.Container != nil {
		return false
	}
	for _, f := range j.Needs.Features {
		if f == "windows" || f == "windows-vm" || f == WindowsNative {
			return true
		}
	}
	return false
}

// CPUOvercommit is how far past its cores a machine's reservations may go
// while its real CPU use stays under MaxCPUUsePct. Cores are a weight, not a
// cap: an overcommitted machine runs jobs a little slower, never kills them,
// and a higher priority keeps its larger weight.
const (
	CPUOvercommit = 2.0
	MaxCPUUsePct  = 85.0
)

// coresFit says whether a job's cores fit: within the machine's cores, or
// past them up to CPUOvercommit while measured CPU leaves room for the job.
// In Interactive mode both leave out the cores kept for the person at it: the
// reservations stay within the rest, and measured CPU under their share.
func coresFit(m model.Machine, u usage, n model.Needs) bool {
	total := m.EffectiveCores()
	cores := bookableCores(m)
	if total <= 0 || cores-u.cores >= n.Cores {
		return true
	}
	if float64(u.cores+n.Cores) > float64(cores)*CPUOvercommit || m.CPUUsePct <= 0 {
		return false
	}
	// The last reading plus what this round already placed, plus this job.
	projected := m.CPUUsePct + 100*float64(u.freshCores+n.Cores)/float64(total)
	return projected <= maxCPUUsePct(m)
}

// maxCPUUsePct is the measured CPU use past which m takes no more
// overcommitted jobs: MaxCPUUsePct, or in Interactive mode the bookable share.
func maxCPUUsePct(m model.Machine) float64 {
	limit := MaxCPUUsePct
	if total := m.EffectiveCores(); total > 0 && InteractiveCores(m) > 0 {
		limit = min(limit, 100*float64(bookableCores(m))/float64(total))
	}
	return limit
}

// MachineFitsNow checks both static fit and live reserved + MemAvailable/PSI capacity.
func MachineFitsNow(m model.Machine, u usage, j model.Job, n model.Needs, now time.Time) bool {
	if !MachineFitsStatic(m, j, n, now) {
		return false
	}
	if u.exclusive || (n.Exclusive && u.jobs > 0) {
		return false
	}
	if !coresFit(m, u, n) {
		return false
	}
	if takesOnlyMacJobs(m) && isMacVMJob(j) && u.macJobs >= MaxMacVMs {
		return false // Apple's licence allows two macOS VMs per Mac
	}
	if InWindowsVM(m, j) && u.winJobs >= MaxWindowsVMs {
		return false
	}
	if m.MemTotalMB > 0 && bookableMemMB(m)-u.memMB < n.MemMB {
		return false
	}
	// Live memory floor: never place if actual MemAvailable cannot cover the job + headroom.
	// A container job in a Docker VM uses the VM's memory, which the host already counts as taken.
	if InDockerVM(m, j) {
		if m.Docker.MemMB > 0 && m.Docker.MemMB-u.vmMemMB < n.MemMB {
			return false
		}
	} else if m.MemAvailMB > 0 && m.MemAvailMB < n.MemMB+memHeadroomMB(m) {
		return false
	}
	if m.MemPSI >= MaxMemPSI {
		return false
	}
	if n.GPUMemMB > 0 && m.TotalGPUMemMB(n.Features...)-u.gpuMemMB < n.GPUMemMB {
		return false
	}
	return true
}

// spreadScore is the share of m's cores and memory still free after placing
// a job there. The fitting machine with the most left wins, so work spreads
// across the fleet instead of piling onto the biggest machine.
func spreadScore(m model.Machine, u usage, cores, memMB int) float64 {
	score := 0.0
	if c := m.EffectiveCores(); c > 0 {
		busy := float64(u.cores)
		// Real use counts when it's higher than the reservations, plus what
		// this round placed after the last reading.
		if real := m.CPUUsePct/100*float64(c) + float64(u.freshCores); real > busy {
			busy = real
		}
		// What Interactive mode keeps for the person counts as busy.
		score += (float64(bookableCores(m)) - busy - float64(cores)) / float64(c)
	}
	if m.MemTotalMB > 0 {
		free := m.MemTotalMB - u.memMB
		if m.MemAvailMB > 0 && m.MemAvailMB < free {
			free = m.MemAvailMB
		}
		score += float64(free-memMB) / float64(m.MemTotalMB)
	}
	return score
}

// overcommits says whether placing cores on m reserves past its physical cores.
func overcommits(m model.Machine, u usage, cores int) bool {
	return m.EffectiveCores() > 0 && u.cores+cores > bookableCores(m)
}

// isLocal says whether m is the coordinator's own machine, where people work.
func isLocal(m model.Machine) bool {
	return m.SSHHost == "local" || m.Name == "local"
}

// WakeableForWork says whether m is asleep (or dozed off after a network
// wake) and Takt may wake it for work by itself: auto-sleep is on, it can
// be woken and put back to sleep, and nobody paused it.
func WakeableForWork(m model.Machine) bool {
	asleep := m.Asleep() || (!m.Online && !m.WaitingForLogin())
	return asleep && m.AutoSleep && m.Power.Ready() && !m.Paused()
}

// awakeAs is m as it will be once woken: online, idle, with no stale live readings.
func awakeAs(m model.Machine) model.Machine {
	m.Online, m.AsleepSince = true, time.Time{}
	m.CPUUsePct, m.MemAvailMB, m.MemPSI = 0, 0, 0
	return m
}

// Plan computes the next batch of scheduling actions from an immutable snapshot.
func Plan(snap Snapshot) []Action {
	now := snap.Now
	if now.IsZero() {
		now = time.Now()
	}

	// Build machine map and current usage.
	machines := make(map[string]model.Machine, len(snap.Machines))
	used := make(map[string]usage, len(snap.Machines))
	for _, m := range snap.Machines {
		machines[m.Name] = m
	}
	reserve := func(m model.Machine, u usage, j model.Job, n model.Needs, cores int) usage {
		u.cores += cores
		u.memMB += n.MemMB
		if InDockerVM(m, j) {
			u.vmMemMB += n.MemMB
		}
		u.gpuMemMB += n.GPUMemMB
		u.jobs++
		if m.OS == "darwin" && isMacVMJob(j) {
			u.macJobs++
		}
		if InWindowsVM(m, j) {
			u.winJobs++
		}
		if n.Exclusive {
			u.exclusive = true
		}
		return u
	}
	for _, r := range snap.Running {
		if r.State != model.StateRunning {
			continue
		}
		n := EffectiveNeeds(r, snap.History)
		used[r.Machine] = reserve(machines[r.Machine], used[r.Machine], r, n, n.Cores)
	}
	// What jobs held this round for a machine being woken will take on it.
	waking := map[string]usage{}

	// Queue order: priority, then age (older jobs first).
	queued := append([]model.Job(nil), snap.Queued...)
	sort.SliceStable(queued, func(i, j int) bool {
		if queued[i].Priority != queued[j].Priority {
			return queued[i].Priority > queued[j].Priority
		}
		return queued[i].CreatedAt.Before(queued[j].CreatedAt)
	})

	var actions []Action
	for _, j := range queued {
		if j.State != model.StateQueued {
			continue
		}
		n := EffectiveNeeds(j, snap.History)
		usageOf := func(name string) MachineUsage {
			u := used[name]
			return MachineUsage{Cores: u.cores, MemMB: u.memMB, VMMemMB: u.vmMemMB, GPUMemMB: u.gpuMemMB, Jobs: u.jobs, MacJobs: u.macJobs, WinJobs: u.winJobs, Exclusive: u.exclusive}
		}
		n, clampNote := ClampNeeds(snap.Machines, usageOf, j, n, now)

		// 1. Every machine that takes the job now: its asked cores first,
		// then an elastic grant of at least half of them.
		type cand struct {
			m            model.Machine
			grantedCores int
		}
		var candidates []cand
		for _, m := range snap.Machines {
			if MachineFitsNow(m, used[m.Name], j, n, now) {
				candidates = append(candidates, cand{m: m, grantedCores: n.Cores})
			}
		}
		if len(candidates) == 0 && n.Cores > 1 {
			minCores := (n.Cores + 1) / 2
			for _, m := range snap.Machines {
				freeCores := bookableCores(m) - used[m.Name].cores
				if freeCores < minCores {
					continue
				}
				elastic := n
				elastic.Cores = min(freeCores, n.Cores)
				if MachineFitsNow(m, used[m.Name], j, elastic, now) {
					candidates = append(candidates, cand{m: m, grantedCores: elastic.Cores})
				}
			}
		}
		if len(candidates) == 0 {
			// Waits. An asleep machine it fits on is woken by the coordinator.
			if w := wakeFor(snap, j, n, waking, now); w != "" && !j.Here {
				waking[w] = reserve(machines[w], waking[w], j, n, n.Cores)
				actions = append(actions, Action{Kind: ActionWait, JobID: j.ID, Machine: w, Reason: "waking " + w + " (no awake machine has room)"})
			}
			continue
		}

		// 2. Spread: a machine that needn't overcommit, then the most free
		// capacity left after the job, then not the coordinator's own
		// machine, then one that already holds the project's newest image
		// (it neither pulls nor builds it).
		warm := snap.WarmImages[j.BuiltImageRepo()]
		better := func(a, b cand) bool {
			ao, bo := overcommits(a.m, used[a.m.Name], a.grantedCores), overcommits(b.m, used[b.m.Name], b.grantedCores)
			if ao != bo {
				return !ao
			}
			as := math.Round(100 * spreadScore(a.m, used[a.m.Name], a.grantedCores, n.MemMB))
			bs := math.Round(100 * spreadScore(b.m, used[b.m.Name], b.grantedCores, n.MemMB))
			if as != bs {
				return as > bs
			}
			if al, bl := isLocal(a.m), isLocal(b.m); al != bl {
				return !al
			}
			if aw, bw := warm[a.m.Name], warm[b.m.Name]; aw != bw {
				return aw
			}
			return a.m.Name < b.m.Name
		}
		// A Windows job goes to a Windows machine when one has room: it
		// starts at once there, where a VM takes minutes to boot.
		if IsWindowsVMJob(j) {
			var native []cand
			for _, c := range candidates {
				if NativeWindows(c.m) && !InWindowsVM(c.m, j) {
					native = append(native, c)
				}
			}
			if len(native) > 0 {
				candidates = native
			}
		}
		best := candidates[0]
		for _, c := range candidates[1:] {
			if better(c, best) {
				best = c
			}
		}

		// 3. Overcommitting an awake machine while one that fits outright
		// sleeps: wake that one and hold the job for it, until the wake
		// deadline passes. A --here job runs here and never waits for it.
		if !j.Here && overcommits(best.m, used[best.m.Name], best.grantedCores) {
			if w := wakeFor(snap, j, n, waking, now); w != "" {
				waking[w] = reserve(machines[w], waking[w], j, n, n.Cores)
				actions = append(actions, Action{
					Kind:    ActionWait,
					JobID:   j.ID,
					Machine: w,
					Reason:  fmt.Sprintf("waking %s (fits without overcommitting %s)", w, displayName(best.m)),
				})
				continue
			}
		}

		start := Action{
			Kind:         ActionStart,
			JobID:        j.ID,
			Machine:      best.m.Name,
			GrantedCores: best.grantedCores,
		}
		if clampNote != "" {
			start.ClampMemMB = n.MemMB
			start.ClampNote = clampNote
		}
		actions = append(actions, start)
		// Account for the reservation now so later placements this round see it.
		u := reserve(best.m, used[best.m.Name], j, n, best.grantedCores)
		u.freshCores += best.grantedCores
		used[best.m.Name] = u
	}

	return actions
}

// wakeFor picks an asleep machine Takt may wake that takes j without
// overcommitting, counting jobs already held for it this round, or "".
// Ties go to the one with the most room left.
func wakeFor(snap Snapshot, j model.Job, n model.Needs, waking map[string]usage, now time.Time) string {
	pick, pickScore := "", 0.0
	for _, m := range snap.Machines {
		if !WakeableForWork(m) || snap.WakeGaveUp[m.Name] {
			continue
		}
		awake, u := awakeAs(m), waking[m.Name]
		if overcommits(awake, u, n.Cores) || !MachineFitsNow(awake, u, j, n, now) {
			continue
		}
		if sc := spreadScore(awake, u, n.Cores, n.MemMB); pick == "" || sc > pickScore {
			pick, pickScore = m.Name, sc
		}
	}
	return pick
}

// GroupFailFast returns Cancel actions for active siblings when a fail-fast job fails.
func GroupFailFast(failed model.Job, active []model.Job) []Action {
	if failed.GroupID == "" || !failed.FailFast {
		return nil
	}
	var actions []Action
	for _, j := range active {
		if j.ID == failed.ID || j.GroupID != failed.GroupID || j.State.Terminal() {
			continue
		}
		actions = append(actions, Action{
			Kind:    ActionCancel,
			JobID:   j.ID,
			Machine: j.Machine,
			Reason:  "fail-fast: sibling " + failed.ID + " failed",
		})
	}
	return actions
}

// SupersedeTargets returns Cancel actions for older active jobs sharing the same supersede key.
func SupersedeTargets(incoming model.Job, active []model.Job) []Action {
	if incoming.SupersedeKey == "" {
		return nil
	}
	var actions []Action
	for _, j := range active {
		if j.ID == incoming.ID || j.SupersedeKey != incoming.SupersedeKey || j.State.Terminal() {
			continue
		}
		actions = append(actions, Action{
			Kind:    ActionCancel,
			JobID:   j.ID,
			Machine: j.Machine,
			Reason:  "superseded by " + incoming.ID,
		})
	}
	return actions
}

// FindInFlightDuplicate returns an active queued/running job with the same dedupe key.
func FindInFlightDuplicate(incoming model.Job, active []model.Job) (model.Job, bool) {
	if incoming.DedupeKey == "" || incoming.NoCache {
		return model.Job{}, false
	}
	for _, j := range active {
		if j.ID != incoming.ID && j.DedupeKey == incoming.DedupeKey &&
			(j.State == model.StateQueued || j.State == model.StateRunning) {
			return j, true
		}
	}
	return model.Job{}, false
}

// displayName is the name people know a machine by: the coordinator's own
// machine is "local" to Takt but its hostname to them.
func displayName(m model.Machine) string {
	if m.Name == "local" && m.Hostname != "" {
		return m.Hostname
	}
	return m.Name
}
