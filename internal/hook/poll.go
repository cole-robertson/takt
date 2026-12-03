package hook

import (
	"regexp"
	"strings"
)

// Agents told never to poll still wrote sleep loops around takt logs,
// takt status or a grep for a job's "takt: ... done" line. The hook denies
// such a loop, and says how to wait instead: takt wait, or the job as a
// background command whose end the harness reports.

const kindPoll = "a polling loop"

var jobID = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// pollLoop is the finding for cmds when they are a loop (while, until,
// for) that sleeps and checks on a Takt job; nil otherwise.
func pollLoop(cmds []command) *Finding {
	var loop, sleeps, takt, status bool
	id := ""
	for _, c := range cmds {
		w := c.texts()
		i := 0
		for i < len(w) && keywords[w[i]] {
			if w[i] == "while" || w[i] == "until" {
				loop = true
			}
			i++
		}
		if i < len(w) && w[i] == "for" {
			loop = true
		}
		if i >= len(w) {
			continue
		}
		prog := progName(w[i])
		switch prog {
		case "sleep":
			sleeps = true
		case "takt":
			if i+1 < len(w) && w[i+1] == "logs" {
				takt = true
			}
			if i+1 < len(w) && w[i+1] == "status" {
				status = true // polling only when the loop looks for a job in it
			}
		case "grep", "egrep", "rg", "ag":
			for _, a := range w[i+1:] {
				if strings.Contains(a, "takt:") {
					takt = true // a grep for a job's "takt: <id> done" line
				}
			}
		}
		for _, a := range w[i:] {
			if id == "" && jobID.MatchString(a) {
				id = a
			}
		}
	}
	if status && id != "" {
		takt = true
	}
	if !loop || !sleeps || !takt {
		return nil
	}
	return &Finding{Kind: kindPoll, Poll: true, JobID: id}
}

// pollReason is what the agent reads for a polling loop.
func pollReason(f *Finding) string {
	wait := "takt wait <job id>"
	if f.JobID != "" {
		wait = "takt wait " + f.JobID
	}
	return "Takt: this loop polls a Takt job. Wait for it instead: run `" + wait + "` (it blocks until the job ends and prints its result), " +
		"as a background command when it may outlast your shell tool's timeout; the harness tells you when it exits. " +
		"Don't read the job's log or its output file until then."
}
