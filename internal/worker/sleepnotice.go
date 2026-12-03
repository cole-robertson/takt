package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"takt.now/takt/internal/link"
)

// SleepReport is what a worker tells its coordinator when its machine is
// about to sleep (Asleep true) and once it woke again (false): POST
// /worker/sleep. Its jobs then go to another machine at once, rather than
// freeze with it until its link is given up on. A coordinator too old to
// know the route answers 404, and notices the link drop instead.
type SleepReport struct {
	Asleep bool `json:"asleep"`
}

// ReportSleep tells the coordinator the machine is about to sleep (true)
// or woke (false), and says which address took it.
func ReportSleep(cfg link.WorkerConfig, asleep bool) (string, error) {
	body, _ := json.Marshal(SleepReport{Asleep: asleep})
	return postToCoordinator(cfg, "/worker/sleep", body)
}

// watchSleep, in the worker service, tells the coordinator each time the
// machine is about to sleep and each time it woke, where the OS says so
// beforehand (sleepNotices).
func watchSleep(ctx context.Context, cfg link.WorkerConfig) {
	notices := sleepNotices(ctx)
	if notices == nil {
		return
	}
	followSleep(ctx, notices, holdSleep, func(asleep bool) {
		what := "is going to sleep"
		if !asleep {
			what = "woke up"
		}
		if u, err := ReportSleep(cfg, asleep); err != nil {
			fmt.Fprintf(os.Stderr, "takt worker: the machine %s; couldn't tell the coordinator (%v)\n", what, err)
		} else {
			fmt.Fprintf(os.Stderr, "takt worker: the machine %s; told the coordinator (%s)\n", what, u)
		}
	})
}

// followSleep holds off sleep (hold, which returns its release) while the
// machine is awake, so a notice that it is about to sleep gives the worker
// the moment it needs to report it; it lets the sleep go on right after.
func followSleep(ctx context.Context, notices <-chan bool, hold func() func(), report func(asleep bool)) {
	release := hold()
	defer func() { release() }()
	for {
		select {
		case <-ctx.Done():
			return
		case asleep, ok := <-notices:
			if !ok {
				return
			}
			if asleep {
				report(true)
				release()
				release = func() {}
				continue
			}
			release()
			release = hold()
			report(false)
		}
	}
}

// parsePrepareForSleep reads what `busctl wait` printed of logind's
// PrepareForSleep signal: "b true" before sleep, "b false" after it.
func parsePrepareForSleep(out string) (asleep, ok bool) {
	for _, line := range strings.Split(out, "\n") {
		switch strings.TrimSpace(line) {
		case "b true":
			return true, true
		case "b false":
			return false, true
		}
	}
	return false, false
}
