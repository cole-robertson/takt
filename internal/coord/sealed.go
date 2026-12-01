package coord

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Queued jobs' secrets outlive a coordinator restart as the sealed boxes the
// submitter made, one per machine, each openable only with that machine's
// worker key. They are never decrypted here: the coordinator can't. Each job's
// boxes are one 0600 file in a 0700 folder beside the database (never in it,
// never in a log), removed when the job ends.

func (c *Coordinator) sealedDir() string { return filepath.Join(c.stateDir, "sealed") }

func (c *Coordinator) sealedPath(jobID string) string {
	return filepath.Join(c.sealedDir(), filepath.Base(jobID)+".json")
}

// keepSealedLocked records a job's sealed secrets in memory and on disk.
func (c *Coordinator) keepSealedLocked(jobID string, sealed map[string]string) error {
	c.sealedSecrets[jobID] = sealed
	return c.writeSealedLocked(jobID, sealed)
}

// renameSealedLocked moves the boxes sealed for machine from to machine to,
// in memory and on disk, for every job still waiting on them. Boxes are
// keyed by machine name, so a machine that changes its name (the
// coordinator's own "local" becoming its worker's name) would otherwise
// leave its queued and retried jobs with no box for it, and they would
// fail with their secrets "missing". A box already kept under to stays.
func (c *Coordinator) renameSealedLocked(from, to string) {
	if from == to {
		return
	}
	for id, sm := range c.sealedSecrets {
		box, ok := sm[from]
		if !ok {
			continue
		}
		moved := make(map[string]string, len(sm))
		for k, v := range sm {
			if k != from {
				moved[k] = v
			}
		}
		if _, have := moved[to]; !have {
			moved[to] = box
		}
		c.sealedSecrets[id] = moved
		if err := c.writeSealedLocked(id, moved); err != nil {
			// Kept in memory; only a restart before the job runs would lose it.
			fmt.Fprintf(os.Stderr, "takt: could not keep job %s's sealed secrets for %s across a restart: %v\n", id, to, err)
		}
	}
}

// writeSealedLocked writes a job's sealed boxes to its file, atomically.
func (c *Coordinator) writeSealedLocked(jobID string, sealed map[string]string) error {
	if err := os.MkdirAll(c.sealedDir(), 0o700); err != nil {
		return err
	}
	_ = os.Chmod(c.sealedDir(), 0o700)
	raw, err := json.Marshal(sealed)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(c.sealedDir(), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.sealedPath(jobID))
}

// dropSealedLocked forgets a finished job's sealed secrets.
func (c *Coordinator) dropSealedLocked(jobID string) {
	delete(c.sealedSecrets, jobID)
	_ = os.Remove(c.sealedPath(jobID))
}

// loadSealed restores the sealed secrets of jobs that haven't ended and
// removes the rest.
func (c *Coordinator) loadSealed() {
	entries, err := os.ReadDir(c.sealedDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(c.sealedDir(), name)
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || strings.HasPrefix(name, ".") {
			_ = os.Remove(path)
			continue
		}
		j, found, _ := c.store.GetJob(id)
		if !found || j.State.Terminal() {
			_ = os.Remove(path)
			continue
		}
		raw, err := os.ReadFile(path)
		var sealed map[string]string
		if err == nil {
			err = json.Unmarshal(raw, &sealed)
		}
		if err != nil || len(sealed) == 0 {
			// runJob fails the job loudly ("secret ... missing after coordinator restart; resubmit").
			fmt.Fprintf(os.Stderr, "takt: sealed secrets of job %s unreadable after restart; it will fail and ask for a resubmit\n", id)
			_ = os.Remove(path)
			continue
		}
		c.sealedSecrets[id] = sealed
	}
}
