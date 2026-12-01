//go:build !windows

package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/sysinstall"
)

// Moving a per-user install to the system install (sudo takt setup) while
// it runs jobs: the system's worker can't follow a job whose runner writes
// into the person's home. So the move waits for them first (on the
// coordinator's own machine its coordinator drains: no new job starts),
// and for any still running after --wait, does what --running says, or
// asks: wait longer, stop them to run again after the move (requeue), or
// leave them running outside Takt. Either way the coordinator learns what
// became of each (sysinstall.MovedJob), so no job just vanishes.

// moveFlags are takt setup's and takt system install's flags for it.
type moveFlags struct {
	running   *string
	wait      *time.Duration
	copyCache *bool
}

func addMoveFlags(fs *flag.FlagSet) moveFlags {
	return moveFlags{
		running:   fs.String("running", "", "Jobs still running in your per-user install after --wait: requeue (stop them, they run again after the move), leave (they run on outside Takt), or wait (longer); asked on a terminal, else requeue"),
		wait:      fs.Duration("wait", 10*time.Minute, "How long the move waits for jobs running in your per-user install to finish"),
		copyCache: fs.Bool("copy-cache", false, "Copy your per-user install's cache when it can be neither moved nor copied by reflinks (another file system), without asking"),
	}
}

// prepareMove waits for person's per-user jobs and decides what becomes of
// those still running; Install records it before the services start.
func prepareMove(person string, f moveFlags) (moved []sysinstall.MovedJob, keys []string, stop []sysinstall.PersonJob) {
	jobs := sysinstall.RunningPersonJobs(person)
	if len(jobs) == 0 {
		return nil, nil, nil
	}
	fmt.Printf("takt: %d job(s) run in %s's own Takt install; the move waits up to %s for them (no new job starts here meanwhile)\n", len(jobs), person, *f.wait)
	stopDrain := drainPersonCoordinator(person)
	defer stopDrain()
	wait := *f.wait
	for {
		jobs = waitPersonJobs(person, wait)
		if len(jobs) == 0 {
			fmt.Println("takt: they finished")
			return nil, nil, nil
		}
		how := *f.running
		if how == "" && isTerminal() {
			fmt.Printf("takt: still running: %s\n", describeJobs(jobs))
			fmt.Print("Wait 10 more minutes (w), stop them to run again after the move (r), or leave them running outside Takt (l)? [r] ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			switch strings.ToLower(strings.TrimSpace(line)) {
			case "w", "wait":
				how = "wait"
			case "l", "leave":
				how = "leave"
			default:
				how = "requeue"
			}
		}
		if how == "" {
			how = "requeue"
		}
		if how == "wait" {
			wait = 10 * time.Minute
			if *f.running == "wait" {
				*f.running = "" // waited as told; ask (or requeue) next time
			}
			continue
		}
		for _, j := range jobs {
			keys = append(keys, j.Key)
			if how == "leave" {
				moved = append(moved, sysinstall.MovedJob{JobID: j.JobID, Attempt: j.Attempt, How: "left", Detail: sysinstall.LeftDetail(person, j)})
			} else {
				moved = append(moved, sysinstall.MovedJob{JobID: j.JobID, Attempt: j.Attempt, How: "requeue"})
			}
		}
		if how == "leave" {
			fmt.Printf("takt: left running outside Takt: %s; the coordinator marks them so\n", describeJobs(jobs))
		} else {
			// Stopped once the per-user install's services are, which would
			// otherwise see them die and give up on them.
			stop = jobs
			fmt.Printf("takt: stopping %s with the per-user install; they run again once the system install is up\n", describeJobs(jobs))
		}
		return moved, keys, stop
	}
}

// waitPersonJobs waits up to d for person's running jobs to end and
// returns those still running.
func waitPersonJobs(person string, d time.Duration) []sysinstall.PersonJob {
	deadline := time.Now().Add(d)
	for {
		jobs := sysinstall.RunningPersonJobs(person)
		if len(jobs) == 0 || time.Now().After(deadline) {
			return jobs
		}
		time.Sleep(2 * time.Second)
	}
}

func describeJobs(jobs []sysinstall.PersonJob) string {
	var ids []string
	for _, j := range jobs {
		ids = append(ids, j.JobID)
	}
	return strings.Join(ids, ", ")
}

// drainPersonCoordinator holds person's per-user coordinator, when it runs
// here, in a drain (no new job starts) until stop; stopping lifts it.
func drainPersonCoordinator(person string) (stop func()) {
	home, _, _, err := sysinstall.LookupPerson(person)
	if err != nil {
		return func() {}
	}
	stateDir := filepath.Join(home, ".local", "state", "takt")
	if runtime.GOOS == "darwin" {
		if d := filepath.Join(home, "Library", "Application Support", "takt"); exists(filepath.Join(d, "coord.sock")) {
			stateDir = d
		}
	}
	if !exists(filepath.Join(stateDir, "coord.sock")) {
		return func() {} // a worker of another machine's coordinator
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = coord.NewClient(stateDir).Drain(ctx) }()
	return cancel
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// askYesNo asks the person on the terminal, or is nil without one.
func askYesNo() func(string) bool {
	if !isTerminal() {
		return nil
	}
	return func(q string) bool {
		fmt.Print(q + " [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y")
	}
}
