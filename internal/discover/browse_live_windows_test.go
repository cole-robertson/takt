package discover

import (
	"context"
	"testing"
	"time"
)

func init() { liveExtra = windowsLiveExtra }

// windowsLiveExtra says what Windows' DNS-SD answers, and what the
// sockets' browse hears, side by side.
func windowsLiveExtra(t *testing.T) {
	browseDebug = t.Logf
	found, err := browseSockets(context.Background(), 3*time.Second)
	t.Logf("sockets: %+v (%v)", found, err)
}
