package coord

import (
	"os"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// Caller is who calls through c from dir: its checkout (dir's git top
// level, or dir), what its jobs carry as Submitter, and TAKT_SESSION.
func (c *Client) Caller(dir string) model.Caller {
	caller := model.Caller{Dir: dir, Session: os.Getenv("TAKT_SESSION")}
	if root, err := gitship.RepoRoot(dir); err == nil && root != "" {
		caller.Dir = root
	}
	if c.Remote() {
		// The coordinator names a job from the network by the machine
		// whose token sent it.
		if cfg, ok, _ := worker.JoinedConfig(); ok {
			caller.Submitter = cfg.Name
		}
	}
	return caller
}
