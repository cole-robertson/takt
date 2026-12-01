package worker

import (
	"encoding/json"
	"os"
	"path/filepath"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/sysinstall"
)

// A job that ran in a person's per-user install when the machine moved to
// Takt's system install (sudo takt setup) has its runtime directory in the
// person's home, where the system's worker neither finds nor reads it. The
// installer records what became of each such job in the system state
// (moved-jobs.json): stopped to run again, or left running outside Takt.
// When the coordinator attaches to one, the worker says so explicitly, and
// the coordinator requeues it or marks it, instead of losing it.

// MovedRequeue and MovedLeft open the InfraError of a job that ran during
// the move: the coordinator requeues the first, and ends the second as
// lost without running it again (it still runs, outside Takt).
const (
	MovedRequeue = "stopped when this machine moved to Takt's system install"
	MovedLeft    = "left running when this machine moved to Takt's system install"
)

// movedJob is the record of jobID's attempt, if the installer made one.
func movedJob(jobID string, attempt int) (sysinstall.MovedJob, bool) {
	sys, ok := paths.SystemInstall()
	if !ok {
		return sysinstall.MovedJob{}, false
	}
	data, err := os.ReadFile(filepath.Join(sys.State, sysinstall.MovedJobsFile))
	if err != nil {
		return sysinstall.MovedJob{}, false
	}
	var all []sysinstall.MovedJob
	if json.Unmarshal(data, &all) != nil {
		return sysinstall.MovedJob{}, false
	}
	for _, m := range all {
		if m.JobID == jobID && m.Attempt == attempt {
			return m, true
		}
	}
	return sysinstall.MovedJob{}, false
}

// movedResult is what Attach reports for a job that ran during the move.
func movedResult(m sysinstall.MovedJob) ExecResult {
	if m.How == "left" {
		msg := MovedLeft + ": Takt doesn't follow it any more"
		if m.Detail != "" {
			msg += "; stop it with " + m.Detail
		}
		return ExecResult{ExitCode: 1, InfraError: msg}
	}
	return ExecResult{ExitCode: 1, InfraError: MovedRequeue + "; it runs again"}
}
