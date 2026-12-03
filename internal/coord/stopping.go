package coord

import (
	"fmt"

	"takt.now/takt/internal/worker"
)

// stoppingLine is what a running job's log says as Takt stops it: that it
// gets TERM, and how long it has before KILL (worker.StopGrace).
func stoppingLine(reason string) string {
	if reason == "" {
		reason = "cancelled"
	}
	return fmt.Sprintf("stopping it (%s): its processes get TERM now, and whatever is left is killed %d seconds later", reason, int(worker.StopGrace.Seconds()))
}
