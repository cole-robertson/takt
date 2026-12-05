// Package launchd loads Takt's per-user LaunchAgents on a Mac.
package launchd

import (
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Seams for tests.
var (
	run   = func(args ...string) ([]byte, error) { return exec.Command("launchctl", args...).CombinedOutput() }
	pause = time.Sleep
)

// Tries and Wait bound how long Reload waits for a job it unloaded to go.
const (
	Tries = 50
	Wait  = 200 * time.Millisecond
)

// Reload loads the agent label from plist into domain (gui/UID) again, so a
// new plist or program takes effect, and starts it. It returns launchctl's
// own words when it can't.
//
// bootout returns before the job is gone, and bootstrap refuses meanwhile
// ("Bootstrap failed: 5: Input/output error"), so when there was a job to
// unload it tries again for a while. When there was none, the first refusal
// stands: without a GUI session (over ssh before anyone logged in) no retry
// helps.
func Reload(domain, label, plist string) error {
	_, err := run("bootout", domain+"/"+label)
	tries := 1
	if err == nil {
		tries = Tries
	}
	var out []byte
	for i := 0; i < tries; i++ {
		if i > 0 {
			pause(Wait)
		}
		if out, err = run("bootstrap", domain, plist); err == nil {
			return nil
		}
	}
	if s := strings.TrimSpace(string(out)); s != "" {
		return fmt.Errorf("%s", s)
	}
	return err
}
