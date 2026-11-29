package sched

import (
	"takt.now/takt/internal/container"
	"takt.now/takt/internal/model"
)

// SidecarMemMB is what j's compose sidecars are reserved (and capped) at:
// their declared limits when every one sets one, else their measured peak
// with 25% margin once a run has measured them, else the declared limits
// plus container.DefaultSidecarMemMB for each that sets none.
func SidecarMemMB(j model.Job, history map[string]model.HistoryStats) int {
	c := j.Container
	if c == nil || len(c.Compose) == 0 {
		return 0
	}
	declared := c.SidecarMemMB
	if declared <= 0 {
		declared = container.DefaultSidecarMemMB
	}
	if c.SidecarsDeclared {
		return declared
	}
	learned := 0
	for _, h := range history {
		if h.Kind != j.Kind || (j.Project != "" && h.Project != "" && h.Project != j.Project) {
			continue
		}
		if h.SidecarPeakMB > learned {
			learned = h.SidecarPeakMB
		}
	}
	if learned <= 0 {
		return declared
	}
	mb := ((int(float64(learned)*1.25) + 255) / 256) * 256
	if mb < 512 {
		mb = 512
	}
	return mb
}
