//go:build !windows

package discover

import (
	"context"
	"time"
)

// Browse asks the network for coordinators and gathers answers for wait.
func Browse(ctx context.Context, wait time.Duration) ([]Found, error) {
	return browseSockets(ctx, wait)
}
