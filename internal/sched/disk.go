package sched

import (
	"sort"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// A machine short of disk takes no job (DiskFullState), but the jobs it
// already runs keep writing: twenty big builds, each let in with a tenth of
// the disk free, filled the rest. So a job also waits until what it usually
// adds to the disk fits beside what the running ones are still to add.

// smallDiskMB is what a job may add to the disk without waiting for room: a
// lint, or tests of a build that is there already.
const smallDiskMB = 256

// unknownBuildSec is how long a job with no runs of its own is taken to
// build for.
const unknownBuildSec = 30 * 60

// diskNeedMB is what a run of j is expected to leave on its machine's disk:
// the 75th percentile of what its own runs did, else of what its project's
// similar jobs did (Job.Family). 0: no run measured any.
func diskNeedMB(j model.Job, history map[string]model.HistoryStats) int {
	own, similar, runs := 0, []float64{}, 0
	for _, h := range history {
		if h.DiskMB <= 0 || j.Project != "" && h.Project != "" && h.Project != j.Project {
			continue
		}
		switch {
		case j.Kind != "" && h.Kind == j.Kind:
			own = max(own, h.DiskMB)
		case j.Family != "" && j.Project != "" && h.Family == j.Family:
			similar = append(similar, float64(h.DiskMB))
			runs += h.DiskRuns
		}
	}
	if own > 0 || runs < MinSimilarRuns {
		return own
	}
	sort.Float64s(similar)
	return int(percentile(similar, 0.75))
}

// diskToComeMB is what a job that is expected to add needMB, and has run for
// age, still adds: less as it nears its usual length, then a quarter, as
// this run may be a longer one. Past twice that length it is taken to have
// built what it will: a server that runs for days holds no disk back.
func diskToComeMB(j model.Job, needMB int, age time.Duration, history map[string]model.HistoryStats) int {
	usual := 0.0
	for _, h := range history {
		if j.Kind != "" && h.Kind == j.Kind && (j.Project == "" || h.Project == "" || h.Project == j.Project) {
			usual = max(usual, h.P50Sec)
		}
	}
	if usual <= 0 {
		usual = unknownBuildSec
	}
	if age.Seconds() >= 2*usual {
		return 0
	}
	return int(float64(needMB) * max(1-age.Seconds()/usual, 0.25))
}

// onWorkDisk says whether what j builds stays on m's own disk (WorkDisk)
// rather than in a VM's.
func onWorkDisk(m model.Machine, j model.Job) bool {
	return !j.Here && !InDockerVM(m, j) && !InWindowsVM(m, j)
}

// refuseDisk says why j would fill m's disk beside the jobs that run there.
// Alone there it always starts: with a tenth of the disk free, waiting
// makes no more room.
func refuseDisk(m model.Machine, u Usage, j model.Job, n model.Needs) Refusal {
	d := m.WorkDisk
	if n.DiskMB <= smallDiskMB || u.DiskMB <= 0 || d == nil || d.SizeBytes == 0 || !onWorkDisk(m, j) {
		return Refusal{}
	}
	room := int((d.FreeBytes+d.IdleBytes)>>20) - int(d.SizeBytes>>20)*paths.MinFreePercent/100 - u.DiskMB
	if room >= n.DiskMB {
		return Refusal{}
	}
	return Refusal{State: fmtGB(max(room, 0)) + " of disk left beside what its jobs still build", Need: fmtGB(n.DiskMB), Busy: true}
}
