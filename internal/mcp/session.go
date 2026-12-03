package mcpserver

import (
	"context"
	"fmt"
	"sync"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
)

// session is what one MCP connection (one agent session) remembers: the
// jobs its run tool submitted, newest last.
type session struct {
	mu   sync.Mutex
	jobs []string
}

// ran notes a job the session's run submitted.
func (s *session) ran(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, id)
}

// newestRun is the last job the session's run submitted, "" before any.
func (s *session) newestRun() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.jobs) == 0 {
		return ""
	}
	return s.jobs[len(s.jobs)-1]
}

// newestJob is the job a wait without job_id waits for: the last one this
// session's run submitted, else the caller's newest in status (running or
// queued before ended, as takt status lists them), and the line that says
// which it picked.
func newestJob(ctx context.Context, client *coord.Client, s *session, caller model.Caller) (id, picked string, err error) {
	if id = s.newestRun(); id != "" {
		picked = "this session's last run"
		if j, ok := currentJob(ctx, client, id); ok {
			picked = fmt.Sprintf("this session's last run, %s", model.JobLine(j, true, time.Now()))
		}
		return id, picked, nil
	}
	st, err := client.Status(ctx)
	if err != nil {
		return "", "", err
	}
	mine := caller.Mine(st)
	if len(mine) == 0 {
		return "", "", fmt.Errorf("no job_id given, and this session has no job to wait for: run submitted none, and status has none running, queued or recent from %s. "+
			`Call wait with {"job_id": "<id>"}, the id run (or takt run) gave`, caller.Dir)
	}
	return mine[0].ID, fmt.Sprintf("your newest job, %s", model.JobLine(mine[0], true, time.Now())), nil
}
