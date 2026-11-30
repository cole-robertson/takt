package worker

import (
	"strings"
	"testing"
)

// The worker's service runs the binary that joined, from the user's own
// directories only: nothing in it names a particular machine or disk.
func TestWorkerUnit(t *testing.T) {
	u := workerUnit("/home/u/.local/bin/takt", "/home/u")
	for _, want := range []string{
		"ExecStart=/home/u/.local/bin/takt worker serve",
		"Restart=always",
		"Environment=PATH=/home/u/.local/bin:/home/u/.local/share/mise/shims:/usr/local/bin:/usr/bin:/bin",
		"WantedBy=default.target",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
}
