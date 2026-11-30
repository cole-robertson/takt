package worker

import (
	"context"
	"errors"
	"fmt"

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
}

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
	Op      string `json:"op"` // ask, progress, share, done, failed
	Arch    string `json:"arch"`
	Format  int    `json:"format"`
	Detail  string `json:"detail,omitempty"`
	Percent int    `json:"percent,omitempty"`
	Size    int64  `json:"size,omitempty"` // share: what the registry would hold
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
