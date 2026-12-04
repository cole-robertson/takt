package mcpserver

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// busyFleet is a status as big as a real busy fleet's, and bigger: 60
// machines with long readiness notes, 300 running and 500 queued jobs with
// long commands, environments and wait reasons, and 50 recent ones. Its
// JSON runs to megabytes, far over what a tool result may hold.
func busyFleet(now time.Time) model.StatusSummary {
	long := strings.Repeat("x", 400)
	st := model.StatusSummary{CoordinatorVersion: "0.1.0+test"}
	for i := range 60 {
		m := model.MachineStatus{
			Machine: model.Machine{Name: fmt.Sprintf("box%02d", i), OS: "linux", Arch: "amd64", Online: true,
				Cores: 24, MemTotalMB: 61440, MemAvailMB: 30000, Features: []string{"linux", "amd64", "docker", long}},
			ReservedCores: 8, ReservedMemMB: 16384, RunningJobs: 5,
		}
		if i%7 == 0 {
			m.Readiness = []model.ReadyItem{{What: "Windows image", Detail: long, Blocking: true}}
		}
		if i%11 == 0 {
			m.PausedSince = now
		}
		st.Machines = append(st.Machines, m)
	}
	job := func(i int, state model.JobState, dir string) model.Job {
		return model.Job{ID: fmt.Sprintf("20261202-000000-%08x", i), Kind: fmt.Sprintf("job %d", i), Command: "bash -lc " + long, Project: "other",
			WorkDir: dir, Env: []string{"A=" + long, "B=" + long}, State: state, Machine: fmt.Sprintf("box%02d", i%60),
			StartedAt: now.Add(-time.Duration(i) * time.Second), WaitReason: "waits for room: " + long, Priority: model.PriorityCheck}
	}
	for i := range 300 {
		dir := "/work/other"
		if i < 3 {
			dir = "/work/mine/.claude/worktrees/agent-1"
		}
		st.Running = append(st.Running, job(i, model.StateRunning, dir))
	}
	for i := range 500 {
		dir := "/work/other"
		if i == 0 {
			dir = "/work/mine"
		}
		st.Queued = append(st.Queued, job(1000+i, model.StateQueued, dir))
	}
	for i := range 50 {
		st.Recent = append(st.Recent, job(5000+i, model.StateDone, "/work/other"))
	}
	return st
}

// mine is the caller busyFleet's jobs from /work/mine belong to.
var mine = model.Caller{Dir: "/work/mine"}

func TestStatusSummaryStaysSmallOnABusyFleet(t *testing.T) {
	now := time.Now()
	st := busyFleet(now)
	full, _ := json.Marshal(st)
	if len(full) < 500_000 {
		t.Fatalf("the synthetic fleet should be big: %d bytes", len(full))
	}
	text := statusSummary(st, mine, 0, now)
	if len(text) > 10_000 {
		t.Fatalf("summary is %d chars:\n%s", len(text), text)
	}
	for _, want := range []string{
		"60 machines", "300 running", "500 queued",
		"- box01: ready, linux/amd64, free 16 of 24 cores, 29.3G of 60.0G, 5 running",
		"box11: jobs off",
		"box07: getting ready, linux/amd64, free 16 of 24 cores, 29.3G of 60.0G, 5 running; Windows image: xxx",
		"- and 20 more",
		"Your jobs (from /work/mine), newest first:",
		"20261202-000000-00000000 \"job 0\" running on box00",
		"20261202-000000-000003e8 \"job 1000\" queued P1: waits for room",
		"Other running jobs (10 of 297)",
		"Other queued jobs (10 of 499)",
		"call status with machine or job_id",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("summary lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "A="+strings.Repeat("x", 10)) {
		t.Error("the summary carries job environments")
	}
	if strings.Contains(text, "bash -lc") {
		t.Error("the summary carries command lines")
	}
	if strings.Index(text, "Your jobs") > strings.Index(text, "Machines:") {
		t.Errorf("the caller's jobs aren't first:\n%s", text)
	}
	if !strings.Contains(text, `"job 10" (other) running`) {
		t.Errorf("another's job lacks its project:\n%s", text)
	}
	if bigger := statusSummary(st, mine, 1000, now); len(bigger) > 20_000 {
		t.Errorf("limit is capped, still %d chars", len(bigger))
	}
}

func TestStatusDetails(t *testing.T) {
	now := time.Now()
	st := busyFleet(now)
	text, err := machineDetails(st, mine, "box07", now)
	if err != nil || !strings.Contains(text, `"name": "box07"`) || !strings.Contains(text, "Running there:") {
		t.Fatalf("box07: %v\n%s", err, text)
	}
	if _, err := machineDetails(st, mine, "nowhere", now); err == nil || !strings.Contains(err.Error(), "box00") {
		t.Errorf("unknown machine: %v", err)
	}
	text, err = jobDetails(st, mine, "20261202-000000-000003e8")
	if err != nil || !strings.Contains(text, `"wait_reason"`) || !strings.Contains(text, "bash -lc") {
		t.Fatalf("own job: %v\n%s", err, text)
	}
	// Another's job comes without its command line and environment.
	text, err = jobDetails(st, mine, "20261202-000000-000003e9")
	if err != nil || !strings.Contains(text, `"kind": "job 1001"`) || strings.Contains(text, "bash -lc") || strings.Contains(text, "A=x") {
		t.Fatalf("another's job: %v\n%s", err, text)
	}
	if _, err := jobDetails(st, mine, "nope"); err == nil {
		t.Error("unknown job")
	}
}

func TestStatusToolAnswersASummary(t *testing.T) {
	cs, _ := agentSession(t)
	text, isErr := callText(t, cs, "status", nil)
	if isErr || !strings.Contains(text, "machines") || !strings.Contains(text, "- kvmbox: ready") || !strings.Contains(text, "laptop: jobs off") {
		t.Fatalf("status: %v\n%s", isErr, text)
	}
	text, isErr = callText(t, cs, "status", map[string]any{"machine": "gpubox"})
	if isErr || !strings.Contains(text, `"name": "gpubox"`) {
		t.Fatalf("status gpubox: %v\n%s", isErr, text)
	}
	// A session stalled at its own memory cap reads that first.
	old := sessionWarning
	sessionWarning = func() string { return "Takt: this session is at its memory cap (12.5G of 12G, 98% stalled)." }
	t.Cleanup(func() { sessionWarning = old })
	text, _ = callText(t, cs, "status", nil)
	if !strings.HasPrefix(text, "Takt: this session is at its memory cap") || !strings.Contains(text, "kvmbox") {
		t.Fatalf("status at the cap:\n%s", text)
	}
}
