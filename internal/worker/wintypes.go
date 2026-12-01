package worker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"takt.now/takt/internal/registry"
)

// What the coordinator and a KVM host say to each other about Windows VMs
// and their image (winkeep.go, winephemeral.go, winshare.go).

// WinVMStart is what the coordinator asks a KVM host to boot.
type WinVMStart struct {
	Machine string   `json:"machine"` // the VM worker's name in Takt
	JobID   string   `json:"job_id"`
	Attempt int      `json:"attempt"`
	Cores   int      `json:"cores"`
	MemMB   int      `json:"mem_mb"`
	URLs    []string `json:"urls"` // where the VM reaches the coordinator, best first
	Pin     string   `json:"pin"`
	Token   string   `json:"token"` // good for this one machine
	// Interactive: someone uses the host, so its jobs' slices get the lowest
	// weights, the VM's too.
	Interactive bool `json:"interactive,omitempty"`
	// Owner names the coordinator that started the job, so only its reaper
	// ever destroys this VM (see OwnsJob).
	Owner string `json:"owner,omitempty"`
	// BinaryPath is the Windows build on the coordinator's own machine;
	// another host fetches it from the coordinator's /bin.
	BinaryPath string `json:"binary_path,omitempty"`

	// What the job's project declares its Windows jobs need (takt.yml
	// windows): the VM boots from the project's own image, which the host
	// builds from its base image the first time (winproject.go).
	Setup   string   `json:"setup,omitempty"`
	Env     []string `json:"env,omitempty"` // NAME=value
	Project string   `json:"project,omitempty"`
	// Host is the host's name in the fleet, for the job's log.
	Host string `json:"host,omitempty"`
	// SetupTimeoutSec bounds building the project's image (0: two hours).
	SetupTimeoutSec int `json:"setup_timeout_sec,omitempty"`
	// SetupFresh runs a setup that failed before again (--no-cache).
	SetupFresh bool `json:"setup_fresh,omitempty"`
}

// Declared says whether the job's project declares what its Windows jobs need.
func (s WinVMStart) Declared() bool { return s.Setup != "" || len(s.Env) > 0 }

// WinSetupBudget is the most building the project's image may take when
// starting s: SetupTimeoutSec, two hours unless set, nothing without one.
func WinSetupBudget(s WinVMStart) time.Duration {
	if !s.Declared() {
		return 0
	}
	if s.SetupTimeoutSec > 0 {
		return time.Duration(s.SetupTimeoutSec) * time.Second
	}
	return 2 * time.Hour
}

// WinVMStarted is what starting a job's VM reports: how long building the
// project's Windows image took, which the job's timeout doesn't count.
type WinVMStarted struct {
	SetupSec float64 `json:"setup_sec,omitempty"`
}

// WinVMStartedPrefix starts the line on stderr where `takt worker
// windows-vm start` reports its WinVMStarted.
const WinVMStartedPrefix = "takt-windows-vm-started: "

// WinSetupExitCode is the exit code of `takt worker windows-vm start` when
// the project's Windows setup failed (WinSetupCachedExitCode: it failed
// before, and the script and the base image are the same).
const (
	WinSetupExitCode       = 3
	WinSetupCachedExitCode = 4
)

// WinSetupError is a project's Windows setup failing: the job fails with
// it (its log has the setup's output), and the same setup on the same base
// image isn't tried again.
type WinSetupError struct {
	Project string
	Step    int // 1-based; 0 when it failed before the first step
	Steps   int
	Code    int
	What    string // the step's first line
	Cached  bool   // it failed before, and wasn't run again
}

func (e *WinSetupError) Error() string {
	where := "its Windows setup"
	if e.Project != "" {
		where = "the Windows setup of " + e.Project
	}
	if e.Step > 0 {
		where += fmt.Sprintf(" failed at step %d of %d", e.Step, e.Steps)
	} else {
		where += " failed"
	}
	return fmt.Sprintf("%s (exit %d)", where, e.Code)
}

// WinProjectRepo is the registry repository of the project image key: by
// its content alone, so every checkout of every repository whose takt.yml
// asks for the same thing shares it, whatever its folder is called.
func WinProjectRepo(key string) string { return "takt/windows-setup/" + key }

// WinProjectTag is the tag of a project's Windows image of key for arch.
func WinProjectTag(key, arch string) string { return key + "-" + arch }

// WinJoin is the join disc's TAKTJOIN.JSON, which the VM's worker reads.
type WinJoin struct {
	Machine   string   `json:"machine"`
	URLs      []string `json:"urls"`
	Pin       string   `json:"pin"`
	Token     string   `json:"token"`
	WorkerKey string   `json:"worker_key"` // the host's: secrets sealed to the host open in its VM
}

// WindowsBinary is the Windows build's file name in the coordinator's /bin.
const WindowsBinary = "takt-windows-amd64.exe"

// WinLeaseRequest is what a host tells the coordinator about its image.
type WinLeaseRequest struct {
	Op      string `json:"op"` // ask, progress, share, done, failed; project, project-share
	Arch    string `json:"arch"`
	Format  int    `json:"format"`
	Detail  string `json:"detail,omitempty"`
	Percent int    `json:"percent,omitempty"`
	Size    int64  `json:"size,omitempty"` // share: what the registry would hold
	// A project's Windows image (ops project and project-share): its key
	// and the project it is for.
	Key     string `json:"key,omitempty"`
	Project string `json:"project,omitempty"`
	// PullOnly: the host can't build the image (a Windows host), so it
	// waits for one to pull rather than take the build lease.
	PullOnly bool `json:"pull_only,omitempty"`
}

// WinLeaseReply is what the coordinator answers.
type WinLeaseReply struct {
	Action   string           `json:"action"` // build, pull, wait, stop, ok
	Holder   string           `json:"holder,omitempty"`
	Detail   string           `json:"detail,omitempty"`
	Percent  int              `json:"percent,omitempty"`
	Why      string           `json:"why,omitempty"`
	Tag      string           `json:"tag,omitempty"`
	Share    bool             `json:"share,omitempty"`
	Registry *registry.Access `json:"registry,omitempty"` // for the coordinator's own machine
}

// WinImageRepo is the registry repository Windows images go to.
const WinImageRepo = "takt/windows-image"

// WinImageTag is the tag of the image of format for arch.
func WinImageTag(format int, arch string) string { return fmt.Sprintf("f%d-%s", format, arch) }

// WindowsImageLease asks the coordinator; main sets it. ErrNoLease means
// the coordinator predates leases, and the host builds its own.
var WindowsImageLease func(ctx context.Context, req WinLeaseRequest) (WinLeaseReply, error)

// ErrNoLease is a coordinator without Windows image leases.
var ErrNoLease = errors.New("the coordinator doesn't share Windows images")

// ReportEvent tells the coordinator about something worth a line in its
// event log (an image build that failed); main sets it.
var ReportEvent func(ctx context.Context, kind, text string) error
