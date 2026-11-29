package sched

import (
	"fmt"
	"sort"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/pkgmap"
	"takt.now/takt/internal/store"
)

const (
	DefaultMemHeadroomMB = 2048 // Keep 2 GB real MemAvailable floor for OS/desktop/agents.
	MaxMemPSI            = 10.0 // Linux PSI some avg10 threshold.
	DefaultEstDuration   = 120.0
	AgingStep            = 10 * time.Minute
)

// Snapshot is the immutable state evaluated by the pure scheduler.
type Snapshot struct {
	Now         time.Time
	Machines    []model.Machine
	Running     []model.Job
	Queued      []model.Job
	History     map[string]model.HistoryStats
	Nominations map[string]Nomination // machineName -> active nomination
}

// Nomination reserves a machine for a high-priority waiting job while victims clear or running work finishes.
type Nomination struct {
	JobID           string
	Machine         string
	ExpectedStartAt time.Time
}

type ActionKind string

const (
	ActionStart    ActionKind = "start"
	ActionNominate ActionKind = "nominate"
	ActionCancel   ActionKind = "cancel"
)

type Action struct {
	Kind         ActionKind
	JobID        string
	Machine      string
	GrantedCores int // Elastic core grant (<= asked cores); 0 means EffectiveNeeds.Cores
	ClampMemMB   int // Set when the job asked more memory than any eligible machine can give
	ClampNote    string
	Reason       string
	ExpectedAt   time.Time
}

// InDockerVM reports a container job on a machine whose Docker runs in a VM (macOS, colima).
func InDockerVM(m model.Machine, j model.Job) bool {
	return j.Container != nil && m.OS == "darwin" && m.Docker != nil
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
	if j.Container.GPU && !m.Docker.GPU {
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
func dockerTooSmall(m model.Machine, j model.Job, n model.Needs) string {
	engine := "Docker"
	if InDockerVM(m, j) {
		engine = "Docker VM"
	}
	minCores := (n.Cores + 1) / 2
	if m.Docker.CPUs > 0 && m.Docker.CPUs < minCores {
		return fmt.Sprintf("%s has %d cores, needs %d", engine, m.Docker.CPUs, minCores)
	}
	return fmt.Sprintf("%s has %s memory, needs %s", engine, fmtGB(m.Docker.MemMB), fmtGB(n.MemMB))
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

func memHeadroomMB(m model.Machine) int {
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
	Exclusive bool
}

// ExplainRefusal returns the exact admission check that prevented j from starting on m right now,
// or "" if j fits on m. Mirrors MachineFitsStatic, MachineFitsNow, and nomination checks.
func ExplainRefusal(m model.Machine, u MachineUsage, j model.Job, n model.Needs, nom *Nomination, now time.Time) string {
	if m.Asleep() {
		return "asleep since " + m.AsleepSince.Local().Format("15:04") + "; Takt wakes it when work needs it"
	}
	if WaitsForVMs(m) {
		return "a stock Mac; it runs jobs once macOS jobs run in Tart VMs"
	}
	if !m.Online {
		return "offline"
	}
	if !m.CooldownUntil.IsZero() && now.Before(m.CooldownUntil) {
		rem := int(m.CooldownUntil.Sub(now).Seconds())
		if rem < 1 {
			rem = 1
		}
		if m.ConsecInfra >= 2 {
			return fmt.Sprintf("resting %ds after %d machine failures in a row", rem, m.ConsecInfra)
		}
		return fmt.Sprintf("resting %ds after a machine failure", rem)
	}
	if j.Priority < m.Constraints.MinPriority {
		return fmt.Sprintf("priority %s < min %s", j.Priority.String(), m.Constraints.MinPriority.String())
	}
	for _, tried := range j.TriedMachines {
		if tried == m.Name {
			return "already tried after infra failure"
		}
	}
	if j.SnapshotRef == "" && j.WorkDir != "" && m.SSHHost != "local" && m.Name != "local" {
		return "no git snapshot (local checkout only)"
	}
	for _, req := range n.Features {
		if !m.HasFeature(req) {
			return "missing feature " + req
		}
		for _, denied := range m.Constraints.DenyFeatures {
			if denied == req {
				return "denies feature " + req
			}
		}
	}
	if !fitsDocker(m, j, n) {
		switch {
		case m.Docker == nil:
			return "no Docker daemon"
		case j.Container.GPU && !m.Docker.GPU:
			return "Docker has no GPU runtime"
		case len(j.Container.Compose) > 0 && !m.Docker.Compose:
			return "no docker compose for sidecars"
		default:
			return dockerTooSmall(m, j, n)
		}
	}
	if takesOnlyMacJobs(m) && j.Container == nil && !asksForMac(n) {
		return "a Mac runs only macOS jobs and container jobs (in its Linux VM)"
	}
	if takesOnlyMacJobs(m) && j.Container == nil && !m.HasFeature("macos-vm") {
		return "its macOS image is still downloading"
	}
	if takesOnlyMacJobs(m) && isMacVMJob(j) && u.MacJobs >= MaxMacVMs {
		return "runs two macOS VMs already, the most Apple allows"
	}
	for _, tool := range n.RequiredTools {
		if !m.HasTool(tool) && !takesOnlyMacJobs(m) {
			if hint := pkgmap.Hint(tool, m.OS, m.PkgManager); hint != "" {
				return fmt.Sprintf("lacks %s (%s)", tool, hint)
			}
			return "lacks " + tool
		}
	}
	minElasticCores := (n.Cores + 1) / 2
	if minElasticCores < 1 {
		minElasticCores = 1
	}
	if m.EffectiveCores() < minElasticCores {
		return fmt.Sprintf("needs %dc (max %dc)", n.Cores, m.EffectiveCores())
	}
	if m.MemTotalMB > 0 && m.MemTotalMB < n.MemMB {
		return fmt.Sprintf("has %s memory in all, needs %s", fmtGB(m.MemTotalMB), fmtGB(n.MemMB))
	}
	if n.GPUMemMB > 0 && m.TotalGPUMemMB() < n.GPUMemMB {
		return fmt.Sprintf("has %s GPU memory in all, needs %s", fmtGB(m.TotalGPUMemMB()), fmtGB(n.GPUMemMB))
	}
	if u.Exclusive {
		return "exclusive job running"
	}
	if n.Exclusive && u.Jobs > 0 {
		return "waiting for idle machine (exclusive)"
	}
	if elastic := (model.Needs{Cores: minElasticCores}); !coresFit(m, usage{cores: u.Cores}, elastic) {
		busy := ""
		if m.CPUUsePct > 0 {
			busy = fmt.Sprintf(" and CPU %.0f%% busy", m.CPUUsePct)
		}
		return fmt.Sprintf("%d of %d cores free%s, needs %d", max(m.EffectiveCores()-u.Cores, 0), m.EffectiveCores(), busy, minElasticCores)
	}
	if free := m.MemTotalMB - u.MemMB; m.MemTotalMB > 0 && free < n.MemMB {
		return fmt.Sprintf("%s of %s memory unreserved, needs %s", fmtGB(max(free, 0)), fmtGB(m.MemTotalMB), fmtGB(n.MemMB))
	}
	headroom := memHeadroomMB(m)
	if InDockerVM(m, j) {
		if m.Docker.MemMB > 0 && m.Docker.MemMB-u.VMMemMB < n.MemMB {
			return fmt.Sprintf("Docker VM has %s of %s memory free, needs %s", fmtGB(max(m.Docker.MemMB-u.VMMemMB, 0)), fmtGB(m.Docker.MemMB), fmtGB(n.MemMB))
		}
	} else if m.MemAvailMB > 0 && m.MemAvailMB < n.MemMB+headroom {
		return fmt.Sprintf("%s memory free right now, needs %s plus %s kept for the system", fmtGB(m.MemAvailMB), fmtGB(n.MemMB), fmtGB(headroom))
	}
	if m.MemPSI >= MaxMemPSI {
		return fmt.Sprintf("memory pressure %.0f%%", m.MemPSI)
	}
	if n.GPUMemMB > 0 && m.TotalGPUMemMB()-u.GPUMemMB < n.GPUMemMB {
		return "GPU VRAM full"
	}
	if nom != nil && nom.JobID != j.ID {
		short := nom.JobID
		if len(short) > 8 {
			short = short[len(short)-8:]
		}
		return "held for waiting job " + short
	}
	return ""
}

// ToolInstallHint returns a short package install hint for common project CLI tools.
func ToolInstallHint(tool string) string {
	hints := map[string]string{
		"mutool":     "install mupdf-tools / brew install mupdf",
		"pdftoppm":   "install poppler / brew install poppler",
		"vips":       "install libvips / brew install vips",
		"ffmpeg":     "install ffmpeg / brew install ffmpeg",
		"magick":     "install imagemagick / brew install imagemagick",
		"soffice":    "install libreoffice / brew install --cask libreoffice",
		"tesseract":  "install tesseract / brew install tesseract",
		"gs":         "install ghostscript / brew install ghostscript",
		"chrome":     "install chromium / chrome-headless-shell",
		"gitleaks":   "install gitleaks / brew install gitleaks",
		"shellcheck": "install shellcheck / brew install shellcheck",
	}
	return hints[tool]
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
//   - When --mem or --cores are omitted (<= 0), sizes from history (p95 + margin) or 512 MB / 1 core.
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
	if j.Needs.MemMB <= 0 {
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
	if !m.Online || m.Asleep() {
		return false
	}
	if !m.CooldownUntil.IsZero() && now.Before(m.CooldownUntil) {
		return false
	}
	if j.Priority < m.Constraints.MinPriority {
		return false
	}
	for _, tried := range j.TriedMachines {
		if tried == m.Name {
			return false
		}
	}
	if j.SnapshotRef == "" && j.WorkDir != "" && m.SSHHost != "local" && m.Name != "local" {
		return false
	}
	if WaitsForVMs(m) {
		return false
	}
	if takesOnlyMacJobs(m) && j.Container == nil && (!asksForMac(n) || !m.HasFeature("macos-vm")) {
		return false // host work stays off a Mac; macOS jobs need its macOS image
	}
	if !featuresFit(m, n) {
		return false
	}
	if !fitsDocker(m, j, n) {
		return false
	}
	for _, tool := range n.RequiredTools {
		if !m.HasTool(tool) && !takesOnlyMacJobs(m) { // a VM brings its own tools
			return false
		}
	}
	minElasticCores := (n.Cores + 1) / 2
	if minElasticCores < 1 {
		minElasticCores = 1
	}
	if m.EffectiveCores() < minElasticCores {
		return false
	}
	if m.MemTotalMB > 0 && m.MemTotalMB < n.MemMB {
		return false
	}
	if n.GPUMemMB > 0 && m.TotalGPUMemMB() < n.GPUMemMB {
		return false
	}
	return true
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
var macVMFeatures = map[string]bool{"darwin": true, "macos": true, "xcode": true, "ios-simulator": true}

// takesOnlyMacJobs says whether m is a Mac that runs jobs only in VMs:
// macOS jobs each in a fresh macOS VM, container jobs in its Linux VM that
// starts on demand. Nothing runs on its stock host.
func takesOnlyMacJobs(m model.Machine) bool {
	return m.Link && m.OS == "darwin" && (m.HasFeature("macos-vm") || m.Docker != nil)
}

// isMacVMJob says whether j would run in a macOS VM on a Mac (not in its
// Linux VM): Apple's two-VM limit counts these.
func isMacVMJob(j model.Job) bool {
	return j.Container == nil
}

func asksForMac(n model.Needs) bool {
	for _, f := range n.Features {
		if f == "darwin" || f == "macos" || f == "xcode" || f == "ios-simulator" {
			return true
		}
	}
	return false
}

// featuresFit says whether m has every feature n needs and refuses none of them.
func featuresFit(m model.Machine, n model.Needs) bool {
	for _, req := range n.Features {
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
func coresFit(m model.Machine, u usage, n model.Needs) bool {
	cores := m.EffectiveCores()
	if cores <= 0 || cores-u.cores >= n.Cores {
		return true
	}
	if float64(u.cores+n.Cores) > float64(cores)*CPUOvercommit || m.CPUUsePct <= 0 {
		return false
	}
	// The last reading plus what this round already placed, plus this job.
	projected := m.CPUUsePct + 100*float64(u.freshCores+n.Cores)/float64(cores)
	return projected <= MaxCPUUsePct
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
	if m.MemTotalMB > 0 && m.MemTotalMB-u.memMB < n.MemMB {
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
	if n.GPUMemMB > 0 && m.TotalGPUMemMB()-u.gpuMemMB < n.GPUMemMB {
		return false
	}
	return true
}

// ScoreMachine returns a higher score for faster, warmer, healthier, less-loaded machines.
func ScoreMachine(m model.Machine, u usage, j model.Job, history map[string]model.HistoryStats) float64 {
	score := 100.0

	// Primary: prefer the least-loaded machine that fits (reserved cores + real CPU + real free RAM).
	if m.EffectiveCores() > 0 {
		freeCoreRatio := float64(m.EffectiveCores()-u.cores) / float64(m.EffectiveCores())
		if freeCoreRatio < 0 {
			freeCoreRatio = 0
		}
		score += freeCoreRatio * 50.0
	}
	cpuIdle := 100.0 - m.CPUUsePct
	if cpuIdle < 0 {
		cpuIdle = 0
	} else if cpuIdle > 100 {
		cpuIdle = 100
	}
	score += (cpuIdle / 100.0) * 35.0
	if m.MemTotalMB > 0 {
		freeMem := m.MemAvailMB - u.memMB
		if freeMem < 0 {
			freeMem = 0
		}
		score += (float64(freeMem) / float64(m.MemTotalMB)) * 25.0
	}

	// Keep local (interactive workstation) slightly less preferred than equally-idle remote workers
	// unless --feature local was explicitly requested.
	if m.SSHHost == "local" || m.Name == "local" {
		score -= 8.0
	}

	// Secondary tie-breakers: speed history, warm env, and reliability.
	if h, ok := history[store.HistoryKey(j.Kind, m.Name)]; ok && h.Samples > 0 {
		if h.P50Sec > 0 {
			score += 150.0 / (10.0 + h.P50Sec) // up to +15
		}
		score -= float64(h.InfraFails) * 15.0
	}
	if m.HasWarmEnv(j.EnvHash) {
		score += 8.0
	}
	if !m.LastSuccessAt.IsZero() {
		score += 2.0
	}
	return score
}

func expectedDuration(j model.Job, machine string, history map[string]model.HistoryStats, useP80 bool) float64 {
	if h, ok := history[store.HistoryKey(j.Kind, machine)]; ok && h.Samples > 0 {
		if useP80 && h.P80Sec > 0 {
			return h.P80Sec
		}
		if h.P50Sec > 0 {
			return h.P50Sec
		}
	}
	if j.Needs.Cores <= 2 && j.Needs.MemMB <= 2048 {
		return 30.0
	}
	return DefaultEstDuration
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
	runningByMachine := make(map[string][]model.Job)
	for _, m := range snap.Machines {
		machines[m.Name] = m
	}
	for _, r := range snap.Running {
		if r.State != model.StateRunning {
			continue
		}
		u := used[r.Machine]
		n := EffectiveNeeds(r, snap.History)
		u.cores += n.Cores
		u.memMB += n.MemMB
		if InDockerVM(machines[r.Machine], r) {
			u.vmMemMB += n.MemMB
		}
		u.gpuMemMB += n.GPUMemMB
		u.jobs++
		if machines[r.Machine].OS == "darwin" && isMacVMJob(r) {
			u.macJobs++
		}
		if n.Exclusive {
			u.exclusive = true
		}
		used[r.Machine] = u
		runningByMachine[r.Machine] = append(runningByMachine[r.Machine], r)
	}

	// Copy active nominations.
	nominations := make(map[string]Nomination, len(snap.Nominations))
	for k, v := range snap.Nominations {
		nominations[k] = v
	}

	// Sort queued jobs: priority desc, then aged FIFO (older jobs first).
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
			return MachineUsage{Cores: u.cores, MemMB: u.memMB, VMMemMB: u.vmMemMB, GPUMemMB: u.gpuMemMB, Jobs: u.jobs, MacJobs: u.macJobs, Exclusive: u.exclusive}
		}
		n, clampNote := ClampNeeds(snap.Machines, usageOf, j, n, now)

		// 1. Find all feasible machines right now (full asked cores first, then elastic >= ceil(cores/2)).
		type cand struct {
			m            model.Machine
			grantedCores int
		}
		var candidates []cand
		for _, m := range snap.Machines {
			if !MachineFitsNow(m, used[m.Name], j, n, now) {
				continue
			}
			// Respect active nomination by a higher-priority job, unless this job fits in the backfill window (p80).
			if nom, ok := nominations[m.Name]; ok && nom.JobID != j.ID {
				p80 := time.Duration(expectedDuration(j, m.Name, snap.History, true) * float64(time.Second))
				if now.Add(p80).After(nom.ExpectedStartAt) {
					continue
				}
			}
			candidates = append(candidates, cand{m: m, grantedCores: n.Cores})
		}
		if len(candidates) == 0 && n.Cores > 1 {
			minCores := (n.Cores + 1) / 2
			for _, m := range snap.Machines {
				freeCores := m.EffectiveCores() - used[m.Name].cores
				if freeCores < minCores {
					continue
				}
				grant := freeCores
				if grant > n.Cores {
					grant = n.Cores
				}
				elasticNeeds := n
				elasticNeeds.Cores = grant
				if !MachineFitsNow(m, used[m.Name], j, elasticNeeds, now) {
					continue
				}
				if nom, ok := nominations[m.Name]; ok && nom.JobID != j.ID {
					p80 := time.Duration(expectedDuration(j, m.Name, snap.History, true) * float64(time.Second))
					if now.Add(p80).After(nom.ExpectedStartAt) {
						continue
					}
				}
				candidates = append(candidates, cand{m: m, grantedCores: grant})
			}
		}

		if len(candidates) > 0 {
			best := candidates[0]
			bestScore := ScoreMachine(best.m, used[best.m.Name], j, snap.History)
			for _, c := range candidates[1:] {
				sc := ScoreMachine(c.m, used[c.m.Name], j, snap.History)
				if sc > bestScore || (sc == bestScore && c.m.Name < best.m.Name) {
					best = c
					bestScore = sc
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
			// Account for reservation immediately so subsequent placements in this tick see it.
			u := used[best.m.Name]
			u.cores += best.grantedCores
			u.freshCores += best.grantedCores
			u.memMB += n.MemMB
			if InDockerVM(best.m, j) {
				u.vmMemMB += n.MemMB
			}
			u.gpuMemMB += n.GPUMemMB
			u.jobs++
			if best.m.OS == "darwin" && isMacVMJob(j) {
				u.macJobs++
			}
			if n.Exclusive {
				u.exclusive = true
			}
			used[best.m.Name] = u
			delete(nominations, best.m.Name)
			continue
		}

		// 2. No machine fits now. Nothing running is ever frozen or evicted
		// for it: frozen jobs were never thawed and hung until their timeout.
		agedCheck := j.Priority == model.PriorityCheck && now.Sub(j.CreatedAt) >= AgingStep
		// 3. Only nominate for ship priority or aged jobs so a newly queued big check job
		// never causes head-of-line blocking for smaller jobs that fit right now.
		if j.Priority == model.PriorityShip || agedCheck {
			if bestM, expectedAt := estimateNextFree(snap.Machines, runningByMachine, j, n, snap.History, now); bestM != "" {
				if _, exists := nominations[bestM]; !exists {
					nominations[bestM] = Nomination{JobID: j.ID, Machine: bestM, ExpectedStartAt: expectedAt}
					actions = append(actions, Action{
						Kind:       ActionNominate,
						JobID:      j.ID,
						Machine:    bestM,
						ExpectedAt: expectedAt,
					})
				}
			}
		}
	}

	return actions
}

func estimateNextFree(
	machines []model.Machine,
	runningByMachine map[string][]model.Job,
	j model.Job,
	n model.Needs,
	history map[string]model.HistoryStats,
	now time.Time,
) (string, time.Time) {
	bestM := ""
	var earliest time.Time
	for _, m := range machines {
		if !MachineFitsStatic(m, j, n, now) {
			continue
		}
		var maxEnd time.Time
		for _, r := range runningByMachine[m.Name] {
			est := time.Duration(expectedDuration(r, m.Name, history, true) * float64(time.Second))
			end := r.StartedAt.Add(est)
			if end.Before(now.Add(30 * time.Second)) {
				rem := 30 * time.Second
				if !r.StartedAt.IsZero() && now.After(r.StartedAt) {
					if quarter := now.Sub(r.StartedAt) / 4; quarter > rem {
						rem = quarter
					}
				}
				end = now.Add(rem)
			}
			if end.After(maxEnd) {
				maxEnd = end
			}
		}
		if maxEnd.IsZero() {
			continue
		}
		if bestM == "" || maxEnd.Before(earliest) {
			bestM = m.Name
			earliest = maxEnd
		}
	}
	return bestM, earliest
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
