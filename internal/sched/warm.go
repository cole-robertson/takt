package sched

import (
	"fmt"
	"time"

	"takt.now/takt/internal/model"
)

// ImageBuildWait is what placement counts for building a project's image on
// a machine that hasn't it: a Linux VM on a Mac or WSL 2 on Windows spent 2
// to 3 minutes on apt and bundle before a one-minute Rails suite. A job that
// runs for less than this goes to a machine with its image ready first, and
// waits up to this long for one when only machines without it have room.
var ImageBuildWait = 3 * time.Minute

// shorterThanABuild says whether j's runs, as its history knows them, take
// less than building its image would: its passing runs' median, the
// longest of its machines'. A job with no history isn't known to be short.
func shorterThanABuild(j model.Job, history map[string]model.HistoryStats) bool {
	if j.BuiltImageRepo() == "" || j.Kind == "" {
		return false
	}
	longest := 0.0
	for _, h := range history {
		if h.Kind != j.Kind || (j.Project != "" && h.Project != "" && h.Project != j.Project) {
			continue
		}
		longest = max(longest, h.P50Sec)
	}
	return longest > 0 && longest < ImageBuildWait.Seconds()
}

// warmBusyMachine is an online machine holding j's image that could run
// it but has no room now, "" when there is none.
func warmBusyMachine(machines []model.Machine, j model.Job, n model.Needs, warm map[string]bool, now time.Time) string {
	for _, m := range machines {
		if warm[m.Name] && m.Online && !m.Asleep() && MachineFitsStatic(m, j, n, now) {
			return m.Name
		}
	}
	return ""
}

// fmtWait words a wait for people: "3 minutes", "90 seconds".
func fmtWait(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		if d == time.Minute {
			return "a minute"
		}
		return fmt.Sprintf("%d minutes", int(d/time.Minute))
	}
	return fmt.Sprintf("%d seconds", int(d/time.Second))
}
