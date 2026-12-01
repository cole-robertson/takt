package sched

import (
	"fmt"
	"time"

	"takt.now/takt/internal/model"
)

// ClampAfter is how long a request that fits a machine's size, but not what it
// has free, waits before it is clamped to what the machine has.
const ClampAfter = 2 * time.Minute

// MemCeilingMB is the most memory m can realistically give j: what is free
// now plus what Takt's own jobs there hold (they end), less the headroom
// admission keeps. A container job in a Docker VM gets the VM's memory.
func MemCeilingMB(m model.Machine, u Usage, j model.Job) int {
	if InDockerVM(m, j) {
		return m.Docker.MemMB
	}
	headroom := memHeadroomMB(m)
	ceiling := m.MemTotalMB - headroom
	if m.MemAvailMB > 0 {
		hostHeld := u.MemMB - u.VMMemMB
		if hostHeld < 0 {
			hostHeld = 0
		}
		if live := m.MemAvailMB + hostHeld - headroom; live < ceiling || ceiling <= 0 {
			ceiling = live
		}
	}
	return ceiling
}

// ClampNeeds shrinks a request no eligible machine could ever satisfy to the
// most the best of them can give, so it runs instead of waiting forever. It
// returns the needs to admit with and a note saying what was clamped, or the
// needs unchanged and "" when something can fit them (or nothing is online to
// judge by, or the best ceiling is too small to be worth running in).
func ClampNeeds(machines []model.Machine, used map[string]Usage, j model.Job, n model.Needs, now time.Time) (model.Needs, string) {
	probe := n
	probe.MemMB = 0
	probe.Cores = 1
	bestMem, bestMemOn, hardBest := 0, "", 0
	bestCores, bestCoresOn := 0, ""
	for _, m := range machines {
		if !MachineFitsStatic(m, j, probe, now) {
			continue
		}
		hard := m.MemTotalMB - memHeadroomMB(m)
		if InDockerVM(m, j) {
			hard = m.Docker.MemMB
		}
		if hard > hardBest {
			hardBest = hard
		}
		if c := MemCeilingMB(m, used[m.Name], j); c > bestMem {
			bestMem, bestMemOn = c, m.Name
		}
		if c := bookableCores(m); c > bestCores {
			bestCores, bestCoresOn = c, m.Name
		}
	}
	if bestMemOn == "" {
		return n, ""
	}
	var notes []string
	// Beyond every machine's size it can never fit; beyond what they have free
	// it might, once other programs let go, so it waits ClampAfter first.
	impossible := n.MemMB > hardBest
	waited := !j.CreatedAt.IsZero() && now.Sub(j.CreatedAt) >= ClampAfter
	// Takt's own guess for a job it has never seen, which the job didn't
	// ask for, isn't worth waiting for: a first `takt run -- echo` on a
	// small machine waited two minutes for 2 GB it never needed.
	guessed := j.Needs.MemMB == 0 && n.MemMB == DefaultMemMB
	if n.MemMB > bestMem && bestMem >= MinLearnedMemMB && (impossible || waited || guessed) {
		clamped := (bestMem / 256) * 256
		if guessed {
			notes = append(notes, fmt.Sprintf("a job Takt hasn't seen gets %dMB, more than %s has free now, so it runs with %dMB (memory cap too); --mem asks for more", n.MemMB, bestMemOn, clamped))
		} else {
			notes = append(notes, fmt.Sprintf("%dMB asked is more than any eligible machine can give, so it runs with %dMB, the most %s can (memory cap too)", n.MemMB, clamped, bestMemOn))
		}
		n.MemMB = clamped
	}
	// Elastic grants go down to half the asked cores; past twice the biggest
	// machine nothing could ever start it.
	if bestCores > 0 && (n.Cores+1)/2 > bestCores {
		notes = append(notes, fmt.Sprintf("%d cores asked, %s has %d, so it runs with %d", n.Cores, bestCoresOn, bestCores, bestCores))
		n.Cores = bestCores
	}
	if len(notes) == 0 {
		return n, ""
	}
	note := notes[0]
	if len(notes) > 1 {
		note += "; " + notes[1]
	}
	return n, note
}

// SystemReserveMB is the memory a machine always keeps for its own system
// (desktop, agents, services): 10% of its RAM, between 2 GB and 8 GB.
func SystemReserveMB(m model.Machine) int {
	r := m.MemTotalMB / 10
	if r < 2048 {
		r = 2048
	}
	if r > 8192 {
		r = 8192
	}
	return r
}

// MemLimit is the most memory any machine that could run j will ever give
// it, online or not: its RAM less SystemReserveMB, or its Docker VM's memory.
// ok is false when no known machine could run j at all.
func MemLimit(machines []model.Machine, j model.Job) (limitMB int, on string, ok bool) {
	for _, m := range machines {
		if m.MemTotalMB <= 0 || !FeaturesFit(m, j.Needs) || !fitsDocker(m, j, model.Needs{}) {
			continue
		}
		usable := m.MemTotalMB - SystemReserveMB(m)
		if InDockerVM(m, j) {
			usable = m.Docker.MemMB
		}
		if usable > limitMB {
			limitMB, on, ok = usable, m.Name, true
		}
	}
	return limitMB, on, ok
}

// RefuseOversized says why j can never run, or "": it asks for more memory
// than any machine that could run it will ever have.
func RefuseOversized(machines []model.Machine, j model.Job) string {
	asked := j.Needs.MemMB
	limit, on, ok := MemLimit(machines, j)
	if asked <= 0 || !ok || asked <= limit {
		return ""
	}
	gb := func(mb int) string { return fmt.Sprintf("%.1f GB", float64(mb)/1024) }
	return fmt.Sprintf("%s asked, but no machine that can run this job ever has that much: the most is %s on %s (its RAM less what the system keeps). Ask for at most %dG, or leave --mem out to size it from history",
		gb(asked), gb(limit), on, limit/1024)
}
