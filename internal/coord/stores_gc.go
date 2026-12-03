package coord

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/filelock"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
)

// StoreMaxAge: the coordinator's store of a repository that took no
// snapshot this long, and that no queued or running job ships from, goes.
// Its next job sends the whole history again, once.
const StoreMaxAge = 14 * 24 * time.Hour

// collectStores removes the stores (repos/<id>.git) no job has used for
// StoreMaxAge: repositories no longer worked on, and the stores worktrees
// had of their own before they shared their repository's. It also removes
// uploads a submitter's broken connection left. It returns what it removed.
func (c *Coordinator) collectStores(now time.Time) []string {
	dir := filepath.Join(c.stateDir, "repos")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	jobs, err := c.store.ListJobsByStates(model.StateQueued, model.StateRunning)
	if err != nil {
		return nil // nothing goes when what's in use is unknown
	}
	inUse := map[string]bool{}
	for _, j := range jobs {
		inUse[j.RepoID] = true
		for _, w := range j.With {
			inUse[w.RepoID] = true
		}
	}
	var removed []string
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if !e.IsDir() {
			// An upload whose request broke before its handler cleaned up.
			if info, err := e.Info(); err == nil && strings.HasPrefix(e.Name(), "upload-") && now.Sub(info.ModTime()) > 24*time.Hour {
				if os.Remove(path) == nil {
					removed = append(removed, e.Name())
				}
			}
			continue
		}
		id, ok := strings.CutSuffix(e.Name(), ".git")
		if !ok || inUse[id] || now.Sub(gitship.LastUsed(path)) < StoreMaxAge {
			continue
		}
		// The lock a local push takes, so none lands in a store going away.
		unlock, err := filelock.Lock(path + ".lock")
		if err != nil {
			continue
		}
		if now.Sub(gitship.LastUsed(path)) >= StoreMaxAge && os.RemoveAll(path) == nil {
			removed = append(removed, e.Name())
		}
		unlock()
	}
	return removed
}

// logCollectedStores runs collectStores and says what went.
func (c *Coordinator) logCollectedStores() {
	if gone := c.collectStores(time.Now()); len(gone) > 0 {
		fmt.Fprintf(os.Stderr, "takt: removed %d repository stores no job used for %d days: %s\n", len(gone), int(StoreMaxAge.Hours()/24), strings.Join(gone, ", "))
	}
}
