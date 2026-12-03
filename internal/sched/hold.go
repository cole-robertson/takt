package sched

import (
	"fmt"
	"time"

	"takt.now/takt/internal/model"
)

// HoldAfter is how long a job that fits a machine's size, but no machine's
// room, waits before Takt keeps one machine for it. Without that, every job
// queued behind it that fits in what frees up starts first, and a large job
// waits for as long as small ones keep coming.
const HoldAfter = 2 * time.Minute

// hold is a machine kept for a waiting job: nothing queued behind the job
// starts there unless it fits beside what the job needs.
type hold struct {
	job model.Job
	n   model.Needs
}

// reserve is m and u as a job queued behind h sees them: with h's needs
// taken, as if it already ran there.
func (h hold) reserve(m model.Machine, u Usage) (model.Machine, Usage) {
	cores := h.n.Cores
	u = u.add(m, h.job, h.n, cores)
	u.fresh += cores
	if m.MemAvailMB > 0 && !InDockerVM(m, h.job) {
		m.MemAvailMB = max(m.MemAvailMB-h.n.MemMB, 1) // 0 would read as unknown
	}
	return m, u
}

// A tiny job (at most TinyCores and TinyMemMB) starts on a kept machine
// even where it doesn't leave the kept job's needs free, while the tiny
// jobs there hold at most TinyRoomCores and TinyRoomMemMB together and the
// kept job fits beside that room. A screenshot or a quick check doesn't wait
// for a large job, and a stream of them can't keep it waiting.
const (
	TinyCores     = 1
	TinyMemMB     = 1024
	TinyRoomCores = 2
	TinyRoomMemMB = 2048
)

func tiny(n model.Needs) bool { return n.Cores <= TinyCores && n.MemMB <= TinyMemMB }

// tinyFits says whether tiny job needs n start on m, kept for h, with
// tiny jobs there already holding taken.
func (h hold) tinyFits(m model.Machine, taken, n model.Needs) bool {
	return tiny(n) &&
		h.n.Cores+TinyRoomCores <= bookableCores(m) && h.n.MemMB+TinyRoomMemMB <= bookableMemMB(m) &&
		taken.Cores+n.Cores <= TinyRoomCores && taken.MemMB+n.MemMB <= TinyRoomMemMB
}

// keptWhy is the wait reason of job j, which would start on machine on
// now, but for h: "mac-x is kept free for app: system tests (P0, needs
// 28 GB and 4 cores), which waits for room there".
func (h hold) keptWhy(on string, j model.Job) string {
	why := fmt.Sprintf("%s is kept free for %s (%s, needs %s), which waits for room there", on, jobLabel(h.job), h.job.Priority, needsWords(h.n))
	if j.Here {
		return why + "; it runs only there, so it starts once that job has"
	}
	return why + "; it starts elsewhere when another machine has room"
}

// heldWhy is the wait reason of the job a machine is kept for.
func heldWhy(on string, n model.Needs) string {
	return fmt.Sprintf("next on %s (waits for %s to free up there; jobs queued behind it start there only if they leave that free)", on, needsWords(n))
}

func needsWords(n model.Needs) string {
	return fmtGB(n.MemMB) + fmt.Sprintf(" and %d %s", n.Cores, plural(n.Cores, "core", "cores"))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// jobLabel names a job for people: its name, else its id.
func jobLabel(j model.Job) string {
	if j.Kind != "" {
		return j.Kind
	}
	return j.ID
}

// holdFor picks the machine to keep for j, which fits no machine's room now,
// or "": none when j has waited less than HoldAfter. It is a machine not
// kept for another job that j fits by size, and where freeing what Takt's
// own jobs hold would make room for it (memory used outside Takt may never
// free up), and of those the one where the least is missing. As nothing
// queued behind j starts on a kept machine, what is missing there only
// shrinks, so the choice moves only to a machine closer still.
func holdFor(snap Snapshot, used map[string]Usage, holds map[string]hold, j model.Job, n model.Needs, now time.Time) string {
	if j.CreatedAt.IsZero() || now.Sub(j.CreatedAt) < HoldAfter {
		return ""
	}
	pick, pickShort := "", 0.0
	for _, m := range snap.Machines {
		if _, kept := holds[m.Name]; kept || !MachineFitsStatic(m, j, n, now) {
			continue
		}
		u := used[m.Name]
		if m.MemTotalMB > 0 && MemCeilingMB(m, u, j) < n.MemMB {
			continue // it never fits there while what isn't Takt's holds on
		}
		if s := shortOf(m, u, j, n); pick == "" || s < pickShort {
			pick, pickShort = m.Name, s
		}
	}
	return pick
}

// shortOf is how much of what j needs m lacks now: the missing share of
// its memory plus the missing share of its cores (and GPU memory), 0 to 3.
func shortOf(m model.Machine, u Usage, j model.Job, n model.Needs) float64 {
	share := func(missing, need int) float64 {
		if missing <= 0 || need <= 0 {
			return 0
		}
		return min(float64(missing)/float64(need), 1)
	}
	missingMem := 0
	if m.MemTotalMB > 0 {
		missingMem = n.MemMB - (bookableMemMB(m) - u.MemMB)
	}
	if InDockerVM(m, j) {
		if m.Docker.MemMB > 0 {
			missingMem = max(missingMem, n.MemMB-(m.Docker.MemMB-u.VMMemMB))
		}
	} else if m.MemAvailMB > 0 {
		missingMem = max(missingMem, n.MemMB+memHeadroomMB(m)-m.MemAvailMB)
	}
	missingCores := minGrant(n.Cores) - (bookableCores(m) - u.Cores)
	s := share(missingMem, n.MemMB) + share(missingCores, minGrant(n.Cores))
	if n.GPUMemMB > 0 {
		s += share(n.GPUMemMB-(m.TotalGPUMemMB(n.Features...)-u.GPUMemMB), n.GPUMemMB)
	}
	return s
}
