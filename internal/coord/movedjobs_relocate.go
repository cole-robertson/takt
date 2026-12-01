package coord

import (
	"path/filepath"

	"takt.now/takt/internal/model"
)

// relocateLogs points the jobs' logs at this state directory's logs when
// they name another: a state directory that moved (a per-user install
// moved into the system install by takt setup) keeps its database's old
// paths, and a job attached again or read back would find no log there.
func (c *Coordinator) relocateLogs() {
	jobs, err := c.store.ListJobsByStates(model.StateQueued, model.StateRunning, model.StateDone, model.StateFailed, model.StateCancelled, model.StateLost)
	if err != nil {
		return
	}
	for _, j := range jobs {
		if j.LogPath == "" || filepath.Dir(j.LogPath) == c.logsDir {
			continue
		}
		j.LogPath = filepath.Join(c.logsDir, filepath.Base(j.LogPath))
		_ = c.store.SaveJob(j)
	}
}
