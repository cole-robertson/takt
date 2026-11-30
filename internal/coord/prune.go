package coord

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// KeepJobsFor is how long finished jobs, and their logs, stay: long enough
// to look back on a month of work. Sizing history is kept by count instead
// (store.HistoryRunsKept), so a job run rarely still sizes well.
const KeepJobsFor = 30 * 24 * time.Hour

// pruneEvery is how often the coordinator prunes.
const pruneEvery = time.Hour

// prune deletes jobs that ended more than KeepJobsFor ago with their logs,
// and trims the history, so the database and the logs stop growing.
func (c *Coordinator) prune() {
	ids, err := c.store.Prune(time.Now().Add(-KeepJobsFor))
	if err != nil {
		fmt.Fprintf(os.Stderr, "takt: pruning old jobs: %v\n", err)
		return
	}
	for _, id := range ids {
		log := filepath.Join(c.logsDir, id+".log")
		_ = os.Remove(log)
		_ = os.Remove(attachOffsetPath(log))
	}
	// Artifacts were once also kept in a blob cache nothing read.
	_ = os.RemoveAll(filepath.Join(c.stateDir, "blobs"))
}
