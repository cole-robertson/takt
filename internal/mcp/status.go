package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/agentscope"
	"takt.now/takt/internal/model"
)

// StatusInput asks for the fleet summary, or the details of one machine or
// one job.
type StatusInput struct {
	Machine string `json:"machine,omitempty" jsonschema:"A machine's name: its full details and the jobs on it, instead of the summary"`
	JobID   string `json:"job_id,omitempty" jsonschema:"A job's id: its full details, instead of the summary"`
	Limit   int    `json:"limit,omitempty" jsonschema:"How many of the other running and queued jobs to list (default 10, at most 50)"`
}

const (
	statusDefaultLimit = 10
	statusMaxLimit     = 50
	statusMaxMachines  = 40
	statusLineMax      = 160
)

// statusSummary is the status tool's answer without arguments: a line per
// machine with its state and free room, the counts, this session's jobs
// (those from its directory) and the first others, a few kilobytes even on
// a busy fleet. The whole status runs to hundreds of kilobytes, more than
// an agent's tool result may hold.
func statusSummary(st model.StatusSummary, dir string, limit int, now time.Time) string {
	if limit <= 0 {
		limit = statusDefaultLimit
	}
	limit = min(limit, statusMaxLimit)
	var b strings.Builder
	ready := 0
	for _, m := range st.Machines {
		if m.MachineState() == model.StateReady {
			ready++
		}
	}
	fmt.Fprintf(&b, "Takt: %d machines (%d ready), %d running, %d queued.", len(st.Machines), ready, len(st.Running), len(st.Queued))
	if st.CoordinatorVersion != "" {
		fmt.Fprintf(&b, " Coordinator takt %s.", st.CoordinatorVersion)
	}
	b.WriteString("\n\nMachines:\n")
	for i, m := range st.Machines {
		if i == statusMaxMachines {
			fmt.Fprintf(&b, "- and %d more\n", len(st.Machines)-i)
			break
		}
		b.WriteString("- " + clip(machineLine(m)) + "\n")
	}

	var mine, running, queued []model.Job
	for _, j := range st.Running {
		if fromDir(j, dir) {
			mine = append(mine, j)
		} else {
			running = append(running, j)
		}
	}
	for _, j := range st.Queued {
		if fromDir(j, dir) {
			mine = append(mine, j)
		} else {
			queued = append(queued, j)
		}
	}
	if len(mine) > 0 {
		fmt.Fprintf(&b, "\nThis session's jobs (from %s):\n", dir)
		for i, j := range mine {
			if i == statusMaxLimit {
				fmt.Fprintf(&b, "- and %d more\n", len(mine)-i)
				break
			}
			b.WriteString("- " + clip(jobLine(j, now)) + "\n")
		}
	}
	section := func(title string, jobs []model.Job) {
		if len(jobs) == 0 {
			return
		}
		if len(jobs) > limit {
			fmt.Fprintf(&b, "\n%s (%d of %d):\n", title, limit, len(jobs))
		} else {
			fmt.Fprintf(&b, "\n%s (%d):\n", title, len(jobs))
		}
		for i, j := range jobs {
			if i == limit {
				break
			}
			b.WriteString("- " + clip(jobLine(j, now)) + "\n")
		}
	}
	section("Other running jobs", running)
	section("Other queued jobs", queued)
	b.WriteString("\nFor one machine or job, call status with machine or job_id. A stopped machine was taken out of use by a person: never use it yourself.")
	return b.String()
}

// machineLine is a machine in one line: its state, and the room it has
// free when it takes jobs.
func machineLine(m model.MachineStatus) string {
	state := m.MachineState()
	line := fmt.Sprintf("%s: %s, %s/%s", m.Name, state, m.OS, m.Arch)
	if m.Coordinator {
		line = fmt.Sprintf("%s (coordinator): %s, %s/%s", m.Name, state, m.OS, m.Arch)
	}
	switch state {
	case model.StateReady, model.StateGettingReady, model.StateNeedsSetup:
		cores := m.Cores - m.ReservedCores
		mem := m.MemTotalMB - m.ReservedMemMB
		if m.InteractiveOn {
			cores -= m.InteractiveCores
			mem -= m.InteractiveMemMB
		}
		if m.MemAvailMB > 0 && m.MemAvailMB < mem {
			mem = m.MemAvailMB
		}
		line += fmt.Sprintf(", free %d of %d cores, %s of %s", max(cores, 0), m.Cores, gb(max(mem, 0)), gb(m.MemTotalMB))
		if m.RunningJobs > 0 {
			line += fmt.Sprintf(", %d running", m.RunningJobs)
		}
		if m.InteractiveOn {
			line += ", interactive"
		}
	}
	for _, r := range m.Readiness {
		if r.Blocking {
			line += "; " + r.What + ": " + r.Detail
			break
		}
	}
	return line
}

// jobLine is a job in one line: id, name, state and where it runs or why
// it waits.
func jobLine(j model.Job, now time.Time) string {
	name := j.Kind
	if name == "" {
		name = j.Command
	}
	line := fmt.Sprintf("%s %q %s", j.ID, name, j.State)
	switch {
	case j.State == model.StateRunning:
		line += " on " + j.Where()
		if !j.StartedAt.IsZero() {
			line += " for " + now.Sub(j.StartedAt).Round(time.Second).String()
		}
	case j.State == model.StateQueued:
		line += " " + j.Priority.String()
		if j.WaitReason != "" {
			line += ": " + j.WaitReason
		}
	}
	return line
}

// fromDir says whether j was submitted from dir or a directory in it (a
// worktree of the session's checkout).
func fromDir(j model.Job, dir string) bool {
	if dir == "" || j.WorkDir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, j.WorkDir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// machineDetails is one machine's full status and the jobs on it.
func machineDetails(st model.StatusSummary, name string, now time.Time) (string, error) {
	for _, m := range st.Machines {
		if m.Name != name {
			continue
		}
		b, _ := json.MarshalIndent(m, "", "  ")
		out := string(b)
		var jobs []string
		for _, j := range st.Running {
			if j.Machine == name {
				jobs = append(jobs, "- "+clip(jobLine(j, now)))
			}
		}
		if len(jobs) > 0 {
			out += "\n\nRunning there:\n" + strings.Join(jobs, "\n")
		}
		return out, nil
	}
	var names []string
	for _, m := range st.Machines {
		names = append(names, m.Name)
	}
	return "", fmt.Errorf("no machine %q (machines: %s)", name, strings.Join(names, ", "))
}

// jobDetails is one job's full record, from the running, queued and recent
// jobs status knows.
func jobDetails(st model.StatusSummary, id string) (string, error) {
	for _, list := range [][]model.Job{st.Running, st.Queued, st.Recent} {
		for _, j := range list {
			if j.ID == id {
				b, _ := json.MarshalIndent(j, "", "  ")
				return string(b), nil
			}
		}
	}
	return "", fmt.Errorf("job %s isn't running, queued or among the recent ones; wait or logs take any job id", id)
}

func clip(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	r := []rune(s)
	if len(r) <= statusLineMax {
		return s
	}
	return string(r[:statusLineMax-3]) + "..."
}

func gb(mb int) string {
	return fmt.Sprintf("%.1fG", float64(mb)/1024)
}

// sessionWarning is what the agent reads when the session this server
// runs in is stalled at its memory cap (Linux only); "" otherwise.
var sessionWarning = func() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	return agentscope.OwnWarning("/sys/fs/cgroup", "/proc")
}

// sessionDir is the directory the agent session works in: the MCP
// server's own, which the agent started it in.
func sessionDir() string {
	dir, _ := os.Getwd()
	return dir
}
