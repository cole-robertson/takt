package worker

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
func ftoa(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

// writeSession gives an agent session scope its memory files: used and its
// MemoryHigh in GiB, and its PSI (some and full avg10).
func writeSession(t *testing.T, dir string, usedGiB, highGiB, some, full float64) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"memory.current":  formatBytes(usedGiB),
		"memory.high":     formatBytes(highGiB),
		"memory.max":      "max\n",
		"memory.pressure": "some avg10=" + ftoa(some) + " avg60=1.00 avg300=0.00 total=1\nfull avg10=" + ftoa(full) + " avg60=1.00 avg300=0.00 total=1\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func formatBytes(gib float64) string { return itoa64(int64(gib*(1<<30))) + "\n" }

// The incident: one Claude Code session sat at its 12G MemoryHigh, 98%
// stalled, and the machine read "pressure 98.2%" while 29G was free. That
// stall is the session's, like a job's at its cap: the machine's figure
// leaves it out, and the session is reported beside it.
func TestASessionStalledAtItsCapIsNotTheMachinesPressure(t *testing.T) {
	root := fakeCgroupTree(t)
	agents := filepath.Join(root, "user.slice", "user-1000.slice", "user@1000.service", "takt.slice", "takt-agents.slice")
	writePSI(t, agents, 99, 90) // a parent counts its children's stalls
	writePSI(t, filepath.Join(root, "user.slice"), 99, 90)
	stalled := filepath.Join(agents, "takt-agent-claude-4242.scope")
	writeSession(t, stalled, 12.5, 12, 99, 98.2)
	writeSession(t, filepath.Join(agents, "takt-agent-codex-77.scope"), 2, 12, 0.4, 0)

	// Its folder: a worktree of a repository named webapp.
	proc := t.TempDir()
	repo := filepath.Join(t.TempDir(), "worktrees", "agent-1")
	_ = os.MkdirAll(filepath.Join(repo, "lib"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: /src/webapp/.git/worktrees/agent-1\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(proc, "4242"), 0o755)
	if err := os.Symlink(filepath.Join(repo, "lib"), filepath.Join(proc, "4242", "cwd")); err != nil {
		t.Fatal(err)
	}

	sessions, dirs := sessionsAtCap(root, proc)
	if len(sessions) != 1 || len(dirs) != 1 || dirs[0] != stalled {
		t.Fatalf("sessions %+v dirs %q", sessions, dirs)
	}
	s := sessions[0]
	if s.Agent != "claude" || s.Project != "webapp" || s.MemMB != 12800 || s.CapMB != 12288 || s.PSIFull != 98.2 {
		t.Fatalf("session %+v", s)
	}
	outside, jobs, _ := splitMemPressure(root, 98.2, dirs...)
	if outside != 0.4 || jobs != 33 {
		t.Fatalf("outside %.2f jobs %.2f, want 0.4 (the other session) and 33", outside, jobs)
	}
	// Without it, as before, the session's stall reads as the machine's.
	if outside, _, _ := splitMemPressure(root, 98.2); outside != 98.2 {
		t.Fatalf("outside %.2f without sessions, want 98.2", outside)
	}
}

// A session stalled far below its cap is the machine short of memory: it
// stays the machine's.
func TestASessionStalledBelowItsCapIsTheMachines(t *testing.T) {
	root := fakeCgroupTree(t)
	agents := filepath.Join(root, "user.slice", "user-1000.slice", "user@1000.service", "takt.slice", "takt-agents.slice")
	writePSI(t, agents, 60, 50)
	writeSession(t, filepath.Join(agents, "takt-agent-claude-1.scope"), 3, 12, 60, 40)
	sessions, dirs := sessionsAtCap(root, t.TempDir())
	if len(sessions) != 0 {
		t.Fatalf("sessions %+v", sessions)
	}
	if outside, _, _ := splitMemPressure(root, 60, dirs...); outside != 60 {
		t.Fatalf("outside %.2f, want 60", outside)
	}
	// Its folder unreadable (another user's): no project, the rest stands.
	if p := sessionProject(t.TempDir(), 1); p != "" {
		t.Fatalf("project %q", p)
	}
}
