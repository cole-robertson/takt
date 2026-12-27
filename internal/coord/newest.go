package coord

import (
	"fmt"
	"net/http"
	"strings"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/selfupdate"
)

// Workers follow the coordinator's version, and nothing moved the
// coordinator itself: a laptop its system had updated ran a newer release
// than the rest of the fleet until someone updated the coordinator's
// machine. That machine's own worker can have the package manager install
// takt, which restarts the coordinator too, so the coordinator tells that
// one worker the newest release its fleet runs.

// serveVersion answers a worker that asks which build to run: this
// coordinator's. Its own worker also hears of a newer release in the fleet.
func (c *Coordinator) serveVersion(w http.ResponseWriter, r *http.Request) {
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if name := c.tokens.machineFor(tok); name != "" && c.tokens.coordinatorMachine(name) {
			if v := c.newerRelease(); v != "" {
				w.Header().Set(selfupdate.NewestHeader, v)
			}
		}
	}
	fmt.Fprintln(w, model.BuildVersion)
}

// newerRelease is the newest release a connected worker runs, "" when none
// is newer than this coordinator. A machine that isn't trusted has no say.
// A pre-release counts only for a coordinator that runs one.
func (c *Coordinator) newerRelease() string {
	ms, err := c.store.ListMachines()
	if err != nil {
		return ""
	}
	newest := model.BuildVersion
	for _, m := range ms {
		if !m.Online || selfupdate.IsPrerelease(m.Version) && !selfupdate.IsPrerelease(model.BuildVersion) || selfupdate.Compare(m.Version, newest) <= 0 || c.submitOff(m.Name) {
			continue
		}
		newest = m.Version
	}
	if newest == model.BuildVersion {
		return ""
	}
	return newest
}
