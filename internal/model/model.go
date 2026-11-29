package model

import (
	"fmt"
	"strings"
	"takt.now/takt/internal/power"
	"time"
)

// Priority is one of four strict classes, highest first.
type Priority int

const (
	PriorityIdle    Priority = 0
	PriorityExplore Priority = 1
	PriorityCheck   Priority = 2
	PriorityShip    Priority = 3
)

func (p Priority) String() string {
	switch p {
	case PriorityShip:
		return "P0"
	case PriorityCheck:
		return "P1"
	case PriorityExplore:
		return "P2"
	case PriorityIdle:
		return "P3"
	default:
		return "unknown"
	}
}

func ParsePriority(s string) (Priority, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "p1", "check":
		return PriorityCheck, nil
	case "p0", "ship":
		return PriorityShip, nil
	case "p2", "explore":
		return PriorityExplore, nil
	case "p3", "idle":
		return PriorityIdle, nil
	default:
		return PriorityCheck, fmt.Errorf("unknown priority %q (use P0, P1, P2, P3 or ship, check, explore, idle)", s)
	}
}

type JobState string

const (
	StateQueued    JobState = "queued"
	StateRunning   JobState = "running"
	StatePaused    JobState = "paused"
	StateDone      JobState = "done"
	StateFailed    JobState = "failed"
	StateCancelled JobState = "cancelled"
	StateLost      JobState = "lost"
)

func (s JobState) Terminal() bool {
	return s == StateDone || s == StateFailed || s == StateCancelled || s == StateLost
}

// Needs declares what a job requires from a machine.
type Needs struct {
	Cores         int      `json:"cores"`
	MemMB         int      `json:"mem_mb"`
	GPUMemMB      int      `json:"gpu_mem_mb,omitempty"`
	Features      []string `json:"features,omitempty"`
	RequiredTools []string `json:"required_tools,omitempty"`
	Exclusive     bool     `json:"exclusive,omitempty"`
	// Set by sched.EffectiveNeeds only: the part of MemMB the job's compose
	// sidecars get. MemMB less this is the job container's own cap.
	SidecarMemMB int `json:"sidecar_mem_mb,omitempty"`
}

// Container says how a job runs in Docker: which image (a ref, or built from the
// project's own Dockerfile) and which compose sidecars start beside it. Paths are
// relative to the repository root.
type Container struct {
	Source      string            `json:"source"`            // what it was detected from, e.g. "Dockerfile" or ".devcontainer/devcontainer.json"
	Project     string            `json:"project,omitempty"` // names its image and cache volumes, the same in every worktree
	Image       string            `json:"image,omitempty"`
	Dockerfile  string            `json:"dockerfile,omitempty"`
	Context     string            `json:"context,omitempty"`
	Target      string            `json:"target,omitempty"`
	BuildArgs   map[string]string `json:"build_args,omitempty"`
	Compose     []string          `json:"compose,omitempty"` // compose files whose services run as sidecars
	Service     string            `json:"service,omitempty"` // the compose service the job itself is
	RunServices []string          `json:"run_services,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	GPU         bool              `json:"gpu,omitempty"`
	User        string            `json:"user,omitempty"` // the devcontainer's remoteUser or containerUser
	// Memory the compose sidecars may use: their declared limits, a default
	// for each that sets none. SidecarsDeclared means every one set a limit.
	SidecarMemMB     int  `json:"sidecar_mem_mb,omitempty"`
	SidecarsDeclared bool `json:"sidecars_declared,omitempty"`
}

// DockerEngine is what a machine's Docker daemon offers. On macOS it is a VM
// (colima), so its CPUs and memory are smaller than the machine's.
type DockerEngine struct {
	Platform string `json:"platform"` // e.g. linux/arm64
	CPUs     int    `json:"cpus"`
	MemMB    int    `json:"mem_mb"`
	GPU      bool   `json:"gpu,omitempty"`     // nvidia runtime available
	Compose  bool   `json:"compose,omitempty"` // docker compose plugin, for sidecars
}

// Constraints are machine-side policies limiting what a host will accept.
type Constraints struct {
	DenyFeatures []string `json:"deny_features,omitempty"`
	MaxCores     int      `json:"max_cores,omitempty"`
	MinPriority  Priority `json:"min_priority,omitempty"`
}

// Machine is a local or SSH-reachable worker host.
type Machine struct {
	Name          string            `json:"name"`
	Hostname      string            `json:"hostname,omitempty"`
	SSHHost       string            `json:"ssh_host"`               // "local" for coordinator host
	Link          bool              `json:"link,omitempty"`         // joined with takt join-command: reached over its own link, not SSH
	Version       string            `json:"version,omitempty"`      // the takt build its worker runs
	FileVault     bool              `json:"filevault,omitempty"`    // macOS disk encryption on: after a reboot, nothing runs until someone logs in
	Power         *power.Info       `json:"power,omitempty"`        // whether it can sleep and be woken over the network
	AsleepSince   time.Time         `json:"asleep_since,omitempty"` // Takt put it to sleep; a magic packet wakes it
	Readiness     []ReadyItem       `json:"readiness,omitempty"`    // what it still needs before it takes some or all jobs
	State         string            `json:"state,omitempty"`        // filled in for status: see MachineState
	AutoSleep     bool              `json:"auto_sleep,omitempty"`   // sleep it when idle, wake it when work needs it
	ShutDownAt    time.Time         `json:"shut_down_at,omitempty"` // its worker said the system was shutting down
	OS            string            `json:"os"`
	Arch          string            `json:"arch"`
	Cores         int               `json:"cores"`
	CPUUsePct     float64           `json:"cpu_use_pct"`
	Load1         float64           `json:"load_1"`
	MemTotalMB    int               `json:"mem_total_mb"`
	MemAvailMB    int               `json:"mem_avail_mb"`
	MemPSI        float64           `json:"mem_psi"` // Linux cgroup/system memory pressure some avg10
	GPUs          []GPU             `json:"gpus,omitempty"`
	FreeDiskGB    int               `json:"free_disk_gb"`
	Features      []string          `json:"features,omitempty"`
	Tools         []string          `json:"tools,omitempty"`       // Installed CLI binaries probed on this worker
	PkgManager    string            `json:"pkg_manager,omitempty"` // pacman | apt | dnf | brew | winget
	Telemetry     *MachineTelemetry `json:"telemetry,omitempty"`
	History       []TelemetryPoint  `json:"history,omitempty"`
	WarmEnvs      []string          `json:"warm_envs,omitempty"`
	PubKey        string            `json:"pub_key,omitempty"` // Base64 NaCl X25519 public key for sealed Takt secrets
	Constraints   Constraints       `json:"constraints,omitempty"`
	Online        bool              `json:"online"`
	OfflineSince  time.Time         `json:"offline_since,omitempty"`
	LastProbeAt   time.Time         `json:"last_probe_at"`
	LastSuccessAt time.Time         `json:"last_success_at"`
	ConsecInfra   int               `json:"consec_infra"`
	Docker        *DockerEngine     `json:"docker,omitempty"` // Reachable Docker daemon, if any
	CooldownUntil time.Time         `json:"cooldown_until"`
}

// TelemetryPoint is one compact time-series sample kept in a short coordinator ring buffer.
type TelemetryPoint struct {
	TS           int64   `json:"ts"`
	CPUUser      float64 `json:"cpu_user"`
	CPUSys       float64 `json:"cpu_sys"`
	MemUsedPct   float64 `json:"mem_pct"`
	MemPSI       float64 `json:"mem_psi"`
	GPUUtil      float64 `json:"gpu_util,omitempty"`
	GPUVramPct   float64 `json:"gpu_vram,omitempty"`
	DiskReadBPS  int64   `json:"disk_r,omitempty"`
	DiskWriteBPS int64   `json:"disk_w,omitempty"`
	NetRxBPS     int64   `json:"net_rx,omitempty"`
	NetTxBPS     int64   `json:"net_tx,omitempty"`
}

// SensorReading is a temperature, fan, or power sensor reading.
type SensorReading struct {
	Name  string  `json:"name"`
	Kind  string  `json:"kind"` // temp | fan | power
	Value float64 `json:"value"`
	Unit  string  `json:"unit"` // °C | rpm | W | %
}

// ProcStat is a grouped process entry (name + process count, OmaStats style).
type ProcStat struct {
	Name   string  `json:"name"`
	Count  int     `json:"count"`
	CPUPct float64 `json:"cpu_pct"`
	MemMB  int     `json:"mem_mb"`
}

// MachineTelemetry holds the latest OmaStats-style snapshot from a worker.
type MachineTelemetry struct {
	CPUUserPct   float64         `json:"cpu_user_pct"`
	CPUSysPct    float64         `json:"cpu_sys_pct"`
	PerCorePct   []float64       `json:"per_core_pct,omitempty"`
	Load1        float64         `json:"load1"`
	Load5        float64         `json:"load5"`
	Load15       float64         `json:"load15"`
	UptimeSec    int64           `json:"uptime_sec"`
	MemAppsMB    int             `json:"mem_apps_mb"`
	MemCachedMB  int             `json:"mem_cached_mb"`
	MemFreeMB    int             `json:"mem_free_mb"`
	SwapTotalMB  int             `json:"swap_total_mb"`
	SwapUsedMB   int             `json:"swap_used_mb"`
	MemPSIFull   float64         `json:"mem_psi_full"`
	DiskTotalGB  int             `json:"disk_total_gb"`
	DiskReadBPS  int64           `json:"disk_read_bps"`
	DiskWriteBPS int64           `json:"disk_write_bps"`
	NetRxBPS     int64           `json:"net_rx_bps"`
	NetTxBPS     int64           `json:"net_tx_bps"`
	Sensors      []SensorReading `json:"sensors,omitempty"`
	TopCPU       []ProcStat      `json:"top_cpu,omitempty"`
	TopMem       []ProcStat      `json:"top_mem,omitempty"`
}

type GPU struct {
	Vendor    string `json:"vendor"`
	Model     string `json:"model"`
	MemMB     int    `json:"mem_mb"`
	MemUsedMB int    `json:"mem_used_mb,omitempty"`
	UtilPct   int    `json:"util_pct,omitempty"`
	TempC     int    `json:"temp_c,omitempty"`
	PowerW    int    `json:"power_w,omitempty"`
	FanPct    int    `json:"fan_pct,omitempty"`
}

// HasFeature reports a probed feature; "on:<name>" pins a job to one machine.
func (m Machine) HasFeature(f string) bool {
	if name, ok := strings.CutPrefix(f, "on:"); ok {
		return name == m.Name || (name == m.Hostname && m.Hostname != "")
	}
	for _, have := range m.Features {
		if have == f {
			return true
		}
	}
	return false
}

func (m Machine) HasTool(tool string) bool {
	for _, have := range m.Tools {
		if have == tool {
			return true
		}
	}
	// Also treat probed features (e.g. chrome, ruby, node, go, docker, postgres) as available tools.
	return m.HasFeature(tool)
}

func (m Machine) HasWarmEnv(envHash string) bool {
	if envHash == "" {
		return false
	}
	for _, e := range m.WarmEnvs {
		if e == envHash {
			return true
		}
	}
	return false
}

// ReadyItem is something a machine still needs before it takes some jobs:
// an image downloading, Docker not running. A blocking item keeps it from
// the jobs it serves; others (the Xcode image while the base image is in)
// only hold the jobs that need them.
type ReadyItem struct {
	What     string `json:"what"`
	Detail   string `json:"detail"`
	Fix      string `json:"fix,omitempty"`     // a command someone runs once; set when it needs setup
	Percent  int    `json:"percent,omitempty"` // download progress, 0-100
	Blocking bool   `json:"blocking,omitempty"`
}

// Machine states, as takt status and the dashboard show them.
const (
	StateReady        = "ready"
	StateGettingReady = "getting ready"
	StateNeedsSetup   = "needs setup"
	StateAsleep       = "asleep"
	StateWaitingLogin = "waiting for login"
	StateOffline      = "offline"
)

// MachineState is what m is doing: ready for jobs, getting ready (a
// download), needing setup (someone runs a fix), asleep, waiting for a
// login (FileVault) or offline.
func (m Machine) MachineState() string {
	switch {
	case m.Asleep():
		return StateAsleep
	case m.WaitingForLogin():
		return StateWaitingLogin
	case !m.Online:
		return StateOffline
	}
	setup, getting := false, false
	for _, r := range m.Readiness {
		if !r.Blocking {
			continue
		}
		if r.Fix != "" {
			setup = true
		} else {
			getting = true
		}
	}
	switch {
	case setup:
		return StateNeedsSetup
	case getting:
		return StateGettingReady
	}
	return StateReady
}

// Asleep says whether Takt put m to sleep and it hasn't woken since.
func (m Machine) Asleep() bool {
	return !m.AsleepSince.IsZero()
}

// WaitingForLogin says whether m is a FileVault Mac that shut down and
// hasn't come back: it runs nothing until someone logs in.
func (m Machine) WaitingForLogin() bool {
	return !m.Online && m.FileVault && !m.ShutDownAt.IsZero()
}

func (m Machine) EffectiveCores() int {
	if m.Constraints.MaxCores > 0 && m.Constraints.MaxCores < m.Cores {
		return m.Constraints.MaxCores
	}
	return m.Cores
}

func (m Machine) TotalGPUMemMB() int {
	total := 0
	for _, g := range m.GPUs {
		total += g.MemMB
	}
	return total
}

// Environment defines a reusable setup per machine per file-hash version.
type Environment struct {
	Name           string   `json:"name"`
	PrepareCommand string   `json:"prepare_command"`
	Files          []string `json:"files,omitempty"`
	VersionHash    string   `json:"version_hash"`
}

// Job is a single unit of work submitted by an agent or CLI.
type Job struct {
	ID            string            `json:"id"`
	Command       string            `json:"command"`
	WorkDir       string            `json:"work_dir,omitempty"`
	WorkSubdir    string            `json:"work_subdir,omitempty"` // Relative subdir inside shipped repo snapshot
	Env           []string          `json:"env,omitempty"`         // Explicit plain K=V pairs from --env (secrets stay in [secrets])
	GitRepo       string            `json:"git_repo,omitempty"`
	GitCommit     string            `json:"git_commit,omitempty"`
	RepoID        string            `json:"repo_id,omitempty"`
	SnapshotRef   string            `json:"snapshot_ref,omitempty"`
	BaseRef       string            `json:"base_ref,omitempty"`    // the default branch's commit, shipped beside the snapshot
	BaseBranch    string            `json:"base_branch,omitempty"` // its name, e.g. main: checkouts get origin/<it>
	ResultRef     string            `json:"result_ref,omitempty"`
	ResultCommit  string            `json:"result_commit,omitempty"`
	PrepareCmd    string            `json:"prepare_cmd,omitempty"`
	Container     *Container        `json:"container,omitempty"` // Set when the job runs in a Docker container
	Inputs        []string          `json:"inputs,omitempty"`
	Artifacts     []string          `json:"artifacts,omitempty"`
	AfterJobID    string            `json:"after_job_id,omitempty"` // Chain: start from this job's result commit
	Detached      bool              `json:"detached,omitempty"`     // True for `takt submit`; false for waiting `takt run`
	Canary        string            `json:"canary,omitempty"`       // run with this staged takt build (deploy canary)
	SubmitterPID  int               `json:"submitter_pid,omitempty"`
	WaitReason    string            `json:"wait_reason,omitempty"`  // Populated live in Status() for queued jobs
	Here          bool              `json:"here,omitempty"`         // --here: runs on the submitting machine, in its working directory as it is
	PinMachine    string            `json:"pin_machine,omitempty"`  // operator-only: Takt's own tools (the canary) run a job on one machine
	PinSource     string            `json:"pin_source,omitempty"`   // Why machine/feature constraints were set (e.g. "--here, set by the submitter")
	Project       string            `json:"project,omitempty"`      // Repo or folder basename (e.g. "chatwithwork")
	RequestedBy   string            `json:"requested_by,omitempty"` // Requesting agent/session (e.g. "Claude Code (w1:pBV)", "Antigravity")
	SecretNames   []string          `json:"secret_names,omitempty"`
	SealedSecrets map[string]string `json:"-"` // In-memory only: machineName -> base64 NaCl sealed box; never persisted.
	Kind          string            `json:"kind"`
	Needs         Needs             `json:"needs"`
	EnvName       string            `json:"env_name,omitempty"`
	EnvHash       string            `json:"env_hash,omitempty"`
	Priority      Priority          `json:"priority"`
	GroupID       string            `json:"group_id,omitempty"`
	FailFast      bool              `json:"fail_fast,omitempty"`
	SupersedeKey  string            `json:"supersede_key,omitempty"`
	DedupeKey     string            `json:"dedupe_key,omitempty"`
	NoCache       bool              `json:"no_cache,omitempty"`
	Preemptible   bool              `json:"preemptible"`
	Owner         string            `json:"owner,omitempty"`
	TimeoutSec    int               `json:"timeout_sec,omitempty"`
	InfraPatterns []string          `json:"infra_patterns,omitempty"`
	State         JobState          `json:"state"`
	Machine       string            `json:"machine,omitempty"`
	ExitCode      int               `json:"exit_code"`
	Reason        string            `json:"reason,omitempty"`
	WasteCause    string            `json:"waste_cause,omitempty"` // superseded, fail_fast, infra, cancelled
	Retries       int               `json:"retries"`
	TriedMachines []string          `json:"tried_machines,omitempty"`
	PeakMemMB     int               `json:"peak_mem_mb,omitempty"`
	SidecarPeakMB int               `json:"sidecar_peak_mb,omitempty"` // compose sidecars' measured peak, summed
	ReservedMemMB int               `json:"reserved_mem_mb,omitempty"`
	ReservedCores int               `json:"reserved_cores,omitempty"`
	MemClampMB    int               `json:"mem_clamp_mb,omitempty"` // Memory it runs with because no eligible machine could give what it asked
	ClampNote     string            `json:"clamp_note,omitempty"`
	AvgCPUCores   float64           `json:"avg_cpu_cores,omitempty"`
	PeakCPUCores  float64           `json:"peak_cpu_cores,omitempty"`
	ShipSec       float64           `json:"ship_sec,omitempty"`
	PrepareSec    float64           `json:"prepare_sec,omitempty"`
	PrepareCached bool              `json:"prepare_cached,omitempty"`
	RunSec        float64           `json:"run_sec,omitempty"`
	SizingHint    string            `json:"sizing_hint,omitempty"`
	CachedFrom    string            `json:"cached_from,omitempty"`
	AttachedTo    string            `json:"attached_to,omitempty"`
	LogPath       string            `json:"log_path,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	StartedAt     time.Time         `json:"started_at"`
	EndedAt       time.Time         `json:"ended_at"`
}

// UsageSummary returns a human-readable summary of what a finished job used vs what it asked.
func (j Job) UsageSummary() string {
	var parts []string
	if j.PeakMemMB > 0 {
		if j.Needs.MemMB > 0 {
			if j.ReservedMemMB > 0 && j.ReservedMemMB < j.Needs.MemMB {
				parts = append(parts, fmt.Sprintf("used %s of %s asked (reserved %s learned, capped at %s)",
					fmtMemShort(j.PeakMemMB), fmtMemShort(j.Needs.MemMB), fmtMemShort(j.ReservedMemMB), fmtMemShort(j.Needs.MemMB)))
			} else {
				parts = append(parts, fmt.Sprintf("used %s of %s asked", fmtMemShort(j.PeakMemMB), fmtMemShort(j.Needs.MemMB)))
			}
		} else if j.ReservedMemMB > 0 {
			parts = append(parts, fmt.Sprintf("used %s of %s reserved", fmtMemShort(j.PeakMemMB), fmtMemShort(j.ReservedMemMB)))
		} else {
			parts = append(parts, fmt.Sprintf("used %s RAM", fmtMemShort(j.PeakMemMB)))
		}
	}
	if j.AvgCPUCores > 0 || j.PeakCPUCores > 0 {
		asked := j.Needs.Cores
		if j.ReservedCores > asked {
			asked = j.ReservedCores
		}
		if asked <= 0 {
			asked = 1
		}
		if j.PeakCPUCores > j.AvgCPUCores+0.3 {
			parts = append(parts, fmt.Sprintf("%.1f of %d cores (peak %.1f)", j.AvgCPUCores, asked, j.PeakCPUCores))
		} else {
			parts = append(parts, fmt.Sprintf("%.1f of %d cores", j.AvgCPUCores, asked))
		}
	}
	if !j.StartedAt.IsZero() && !j.EndedAt.IsZero() && j.EndedAt.After(j.StartedAt) {
		dur := j.EndedAt.Sub(j.StartedAt).Seconds()
		parts = append(parts, fmtDurShort(dur))
	}
	if j.ShipSec > 0 || j.PrepareSec > 0 || j.PrepareCached || j.RunSec > 0 {
		var phases []string
		if j.ShipSec > 0 {
			phases = append(phases, "ship "+fmtDurShort(j.ShipSec))
		}
		if j.PrepareCached {
			phases = append(phases, "prepare 0s (cached)")
		} else if j.PrepareSec > 0 {
			phases = append(phases, "prepare "+fmtDurShort(j.PrepareSec))
		}
		if j.RunSec > 0 {
			phases = append(phases, "run "+fmtDurShort(j.RunSec))
		}
		if len(phases) > 0 {
			parts = append(parts, "["+strings.Join(phases, ", ")+"]")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	s := strings.Join(parts, ", ")
	if j.Machine != "" {
		s += " on " + j.Machine
	}
	return s
}

func fmtMemShort(mb int) string {
	if mb >= 1024 {
		g := float64(mb) / 1024.0
		if mb%1024 == 0 {
			return fmt.Sprintf("%dG", mb/1024)
		}
		return fmt.Sprintf("%.1fG", g)
	}
	return fmt.Sprintf("%dM", mb)
}

func fmtDurShort(sec float64) string {
	if sec < 60 {
		return fmt.Sprintf("%.1fs", sec)
	}
	m := int(sec) / 60
	s := int(sec) % 60
	return fmt.Sprintf("%dm%02ds", m, s)
}

// HistoryStats summarizes measured performance for (project, kind, machine).
type HistoryStats struct {
	Project       string  `json:"project,omitempty"`
	Kind          string  `json:"kind"`
	Machine       string  `json:"machine"`
	Samples       int     `json:"samples"`             // passing runs (durations)
	SizeRuns      int     `json:"size_runs,omitempty"` // runs that teach sizing (see store.TeachesSizing)
	P50Sec        float64 `json:"p50_sec"`
	P80Sec        float64 `json:"p80_sec"`
	PeakMemMB     int     `json:"peak_mem_mb"`
	P95MemMB      int     `json:"p95_mem_mb"`
	SidecarPeakMB int     `json:"sidecar_peak_mb,omitempty"` // highest compose sidecar total measured
	P95AvgCores   float64 `json:"p95_avg_cores"`             // p95 of each run's average cores: what it keeps busy, not its bursts
	PassCount     int     `json:"pass_count"`
	InfraFails    int     `json:"infra_fails"`
}

// StatusSummary is returned by takt status and the MCP status tool.
type StatusSummary struct {
	CoordinatorVersion string             `json:"coordinator_version,omitempty"`
	Machines           []MachineStatus    `json:"machines"`
	Running            []Job              `json:"running"`
	Queued             []Job              `json:"queued"`
	Recent             []Job              `json:"recent"`
	MedianSubmitSec    float64            `json:"median_submit_sec"`
	P90SubmitSec       float64            `json:"p90_submit_sec"`
	WasteHours         map[string]float64 `json:"waste_hours"`
	CacheHits          int                `json:"cache_hits"`
	DedupeHits         int                `json:"dedupe_hits"`
}

type MachineStatus struct {
	Machine
	ReservedCores int `json:"reserved_cores"`
	ReservedMemMB int `json:"reserved_mem_mb"`
	RunningJobs   int `json:"running_jobs"`
}
