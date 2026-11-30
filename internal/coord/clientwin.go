package coord

import (
	"context"
	"strings"
	"time"

	"takt.now/takt/internal/worker"
)

// WindowsImageLease asks the coordinator about this machine's Windows
// image (see windowsImageLease). A coordinator from before leases answers
// 404: worker.ErrNoLease.
func (c *Client) WindowsImageLease(ctx context.Context, req worker.WinLeaseRequest) (worker.WinLeaseReply, error) {
	var out worker.WinLeaseReply
	err := c.doJSON(ctx, "POST", "/windows-image", req, &out)
	if err != nil && (strings.Contains(err.Error(), "404 page not found") || strings.Contains(err.Error(), "Not Found")) {
		return out, worker.ErrNoLease
	}
	return out, err
}

// ReportEvent adds a line to the coordinator's event log, from this machine.
func (c *Client) ReportEvent(ctx context.Context, kind, text string) error {
	return c.doJSON(ctx, "POST", "/worker/event", WorkerEvent{Kind: kind, Text: text, At: time.Now(), Retryable: kind == "image"}, nil)
}

// UseForWindowsImages has the worker package reach the coordinator for its
// Windows image (the lease) and its event log, the way this process's
// client does: the socket on the coordinator's machine, the worker's link
// elsewhere.
func UseForWindowsImages(stateDir string) {
	worker.WindowsImageLease = func(ctx context.Context, req worker.WinLeaseRequest) (worker.WinLeaseReply, error) {
		return NewClient(stateDir).WindowsImageLease(ctx, req)
	}
	worker.ReportEvent = func(ctx context.Context, kind, text string) error {
		return NewClient(stateDir).ReportEvent(ctx, kind, text)
	}
}

// KeepLocalWindowsImage gets the coordinator's own machine its Windows
// image, as a worker service does on the others.
func (c *Coordinator) KeepLocalWindowsImage(ctx context.Context) { c.keepLocalWindowsImage(ctx) }
