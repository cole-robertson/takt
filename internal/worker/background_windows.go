//go:build windows

package worker

import (
	"fmt"
	"os"
	"os/exec"
)

// background describes a process the worker starts apart from itself, so
// it outlives the worker: a Windows image build, a VM. On Windows only its
// environment and its log apply; the rest names a systemd unit elsewhere.
type background struct {
	unit        string
	slice       string
	description string
	maxSec      int
	env         []string // NAME=VALUE for it alone
	log         string   // where its output goes ("" drops it)
}

// startBackground starts argv as b, with no window and outside the
// worker's Job Object when it may leave it (startDetached), and lets it
// go: it knows no pid to return.
func startBackground(b background, argv ...string) (pid int, err error) {
	out, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if b.log != "" {
		out, err = os.OpenFile(b.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	}
	if err != nil {
		return 0, err
	}
	defer out.Close()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Env = append(os.Environ(), b.env...)
	if err := startDetached(cmd); err != nil {
		return 0, fmt.Errorf("start %s: %w", b.unit, err)
	}
	return 0, nil
}
