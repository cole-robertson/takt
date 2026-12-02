package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"takt.now/takt/internal/link"
)

// LidReport is what a worker tells its coordinator of its lid (POST
// /worker/lid): Closed says it closed with a lid action that sleeps the
// machine, false that it opened again. A coordinator too old to know the
// route answers 404, and the worker's probes say it again (model.Machine's
// LidClosed), which an older coordinator ignores.
type LidReport struct {
	Closed bool `json:"closed"`
}

// watchLid, in the worker service, tells the coordinator each time the lid
// closes (with a lid action that sleeps the machine) or opens, so it sends
// the jobs running here back to the queue at once and gives this machine
// none while the lid stays closed. Windows may sleep a second or two after
// the lid closes: the report goes to every coordinator address at once.
func watchLid(ctx context.Context, cfg link.WorkerConfig) {
	changes := lidChanges()
	if changes == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case closed := <-changes:
			what := "opened"
			if closed {
				what = "closed"
			}
			if u, err := ReportLid(cfg, closed); err != nil {
				fmt.Fprintf(os.Stderr, "takt worker: the lid was %s; couldn't tell the coordinator (%v); its next probe says so\n", what, err)
			} else {
				fmt.Fprintf(os.Stderr, "takt worker: the lid was %s; told the coordinator (%s)\n", what, u)
			}
		}
	}
}

// ReportLid tells the coordinator the lid closed (true) or opened, and
// says which address took it.
func ReportLid(cfg link.WorkerConfig, closed bool) (string, error) {
	body, _ := json.Marshal(LidReport{Closed: closed})
	return postToCoordinator(cfg, "/worker/lid", body)
}
