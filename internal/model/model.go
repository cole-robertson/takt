package model

import (
	"fmt"
	"strings"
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
		return "ship"
	case PriorityCheck:
		return "check"
	case PriorityExplore:
		return "explore"
	case PriorityIdle:
		return "idle"
	default:
		return "unknown"
	}
}

func ParsePriority(s string) (Priority, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "check":
		return PriorityCheck, nil
	case "ship":
		return PriorityShip, nil
	case "explore":
		return PriorityExplore, nil
	case "idle":
		return PriorityIdle, nil
	default:
		return PriorityCheck, fmt.Errorf("unknown priority %q (use ship, check, explore, idle)", s)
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
	Cores     int      `json:"cores"`
	MemMB     int      `json:"mem_mb"`
	GPUMemMB  int      `json:"gpu_mem_mb,omitempty"`
	Features  []string `json:"features,omitempty"`
	Exclusive bool     `json:"exclusive,omitempty"`
}

// Constraints are machine-side policies limiting what a host will accept.
type Constraints struct {
	DenyFeatures []string `json:"deny_features,omitempty"`
	MaxCores     int      `json:"max_cores,omitempty"`
	MinPriority  Priority `json:"min_priority,omitempty"`
}

// Machine is a local or SSH-reachable worker host.
type Machine struct {
	Name          string      `json:"name"`
	SSHHost       string      `json:"ssh_host"` // "local" for coordinator host
	OS            string      `json:"os"`
	Arch          string      `json:"arch"`
	Cores         int         `json:"cores"`
	MemTotalMB    int         `json:"mem_total_mb"`
	MemAvailMB    int         `json:"mem_avail_mb"`
	MemPSI        float64     `json:"mem_psi"` // Linux cgroup/system memory pressure some avg10
	GPUs          []GPU       `json:"gpus,omitempty"`
	FreeDiskGB    int         `json:"free_disk_gb"`
	Features      []string    `json:"features,omitempty"`
	WarmEnvs      []string    `json:"warm_envs,omitempty"`
	PubKey        string      `json:"pub_key,omitempty"` // Base64 NaCl X25519 public key for sealed Takt secrets
	Constraints   Constraints `json:"constraints,omitempty"`
	Online        bool        `json:"online"`
	LastProbeAt   time.Time   `json:"last_probe_at"`
	LastSuccessAt time.Time   `json:"last_success_at"`
	ConsecInfra   int         `json:"consec_infra"`
	CooldownUntil time.Time   `json:"cooldown_until"`
}

type GPU struct {
	Vendor string `json:"vendor"`
	Model  string `json:"model"`
	MemMB  int    `json:"mem_mb"`
}

func (m Machine) HasFeature(f string) bool {
	for _, have := range m.Features {
		if have == f {
			return true
		}
	}
	return false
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
	ID            string    `json:"id"`
	Command       string            `json:"command"`
	WorkDir       string            `json:"work_dir,omitempty"`
	GitRepo       string            `json:"git_repo,omitempty"`
	GitCommit     string            `json:"git_commit,omitempty"`
	RepoID        string            `json:"repo_id,omitempty"`
	SnapshotRef   string            `json:"snapshot_ref,omitempty"`
	ResultRef     string            `json:"result_ref,omitempty"`
	ResultCommit  string            `json:"result_commit,omitempty"`
	PrepareCmd    string            `json:"prepare_cmd,omitempty"`
	Inputs        []string          `json:"inputs,omitempty"`
	Artifacts     []string          `json:"artifacts,omitempty"`
	AfterJobID    string            `json:"after_job_id,omitempty"` // Chain: start from this job's result commit
	OntoBranch    string            `json:"onto_branch,omitempty"`  // Auto-land onto this branch when job passes
	BaseSHA       string            `json:"base_sha,omitempty"`     // origin/<onto_branch> SHA when job was submitted
	LandedSHA     string            `json:"landed_sha,omitempty"`
	SecretNames   []string          `json:"secret_names,omitempty"`
	SealedSecrets map[string]string `json:"-"` // In-memory only: machineName -> base64 NaCl sealed box; never persisted.
	Kind          string            `json:"kind"`
	Needs         Needs     `json:"needs"`
	EnvName       string    `json:"env_name,omitempty"`
	EnvHash       string    `json:"env_hash,omitempty"`
	Priority      Priority  `json:"priority"`
	GroupID       string    `json:"group_id,omitempty"`
	FailFast      bool      `json:"fail_fast,omitempty"`
	SupersedeKey  string    `json:"supersede_key,omitempty"`
	DedupeKey     string    `json:"dedupe_key,omitempty"`
	NoCache       bool      `json:"no_cache,omitempty"`
	Preemptible   bool      `json:"preemptible"`
	Owner         string    `json:"owner,omitempty"`
	TimeoutSec    int       `json:"timeout_sec,omitempty"`
	InfraPatterns []string  `json:"infra_patterns,omitempty"`
	State         JobState  `json:"state"`
	Machine       string    `json:"machine,omitempty"`
	ExitCode      int       `json:"exit_code"`
	Reason        string    `json:"reason,omitempty"`
	WasteCause    string    `json:"waste_cause,omitempty"` // superseded, fail_fast, infra, cancelled
	Retries       int       `json:"retries"`
	TriedMachines []string  `json:"tried_machines,omitempty"`
	PeakMemMB     int       `json:"peak_mem_mb,omitempty"`
	CachedFrom    string    `json:"cached_from,omitempty"`
	AttachedTo    string    `json:"attached_to,omitempty"`
	LogPath       string    `json:"log_path,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	StartedAt     time.Time `json:"started_at"`
	EndedAt       time.Time `json:"ended_at"`
}

// HistoryStats summarizes measured performance for (kind, machine).
type HistoryStats struct {
	Kind       string  `json:"kind"`
	Machine    string  `json:"machine"`
	Samples    int     `json:"samples"`
	P50Sec     float64 `json:"p50_sec"`
	P80Sec     float64 `json:"p80_sec"`
	PeakMemMB  int     `json:"peak_mem_mb"`
	PassCount  int     `json:"pass_count"`
	InfraFails int     `json:"infra_fails"`
}

// StatusSummary is returned by takt status and the MCP status tool.
type StatusSummary struct {
	Machines        []MachineStatus  `json:"machines"`
	Running         []Job            `json:"running"`
	Queued          []Job            `json:"queued"`
	Recent          []Job            `json:"recent"`
	MedianSubmitSec float64          `json:"median_submit_sec"`
	P90SubmitSec    float64          `json:"p90_submit_sec"`
	WasteHours      map[string]float64 `json:"waste_hours"`
	CacheHits       int              `json:"cache_hits"`
	DedupeHits      int              `json:"dedupe_hits"`
}

type MachineStatus struct {
	Machine
	ReservedCores int `json:"reserved_cores"`
	ReservedMemMB int `json:"reserved_mem_mb"`
	RunningJobs   int `json:"running_jobs"`
}

// LandEntry represents one branch queued in `takt land`.
type LandEntry struct {
	ID         string    `json:"id"`
	RepoRoot   string    `json:"repo_root"`
	Branch     string    `json:"branch"`
	HeadSHA    string    `json:"head_sha"`
	Worktree   string    `json:"worktree"`
	Status     string    `json:"status"` // waiting, running, landed, failed, conflict, cancelled
	Message    string    `json:"message,omitempty"`
	LandedSHA  string    `json:"landed_sha,omitempty"`
	LogPath    string    `json:"log_path,omitempty"`
	FrontOrder int       `json:"front_order,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
}
