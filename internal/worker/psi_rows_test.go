package worker

import (
	"os"
	"path/filepath"
	"testing"
)

// A session's biggest processes go with it, by program and first argument
// (a full command line can carry a secret), the agent itself left out.
func TestASessionAtItsCapNamesItsBiggestProcesses(t *testing.T) {
	root := fakeCgroupTree(t)
	scope := filepath.Join(root, "user.slice", "user-1000.slice", "user@1000.service", "takt.slice", "takt-agents.slice", "takt-agent-claude-4242.scope")
	writeSession(t, scope, 12.5, 12, 99, 98.2)
	_ = os.WriteFile(filepath.Join(scope, "cgroup.procs"), []byte("4242\n600\n601\n"), 0o644)
	proc := t.TempDir()
	for pid, p := range map[string]struct{ kb, cmd string }{
		"4242": {"2000000", "/usr/bin/claude\x00"},
		"600":  {"3300000", "/usr/bin/ruby\x00-Itest\x00bin/minitest-queue\x00--token=abc\x00"},
		"601":  {"900000", "/usr/bin/ruby\x00worker\x00"},
	} {
		_ = os.MkdirAll(filepath.Join(proc, pid), 0o755)
		_ = os.WriteFile(filepath.Join(proc, pid, "status"), []byte("VmRSS:\t"+p.kb+" kB\n"), 0o644)
		_ = os.WriteFile(filepath.Join(proc, pid, "cmdline"), []byte(p.cmd), 0o644)
	}
	sessions, _ := sessionsAtCap(root, proc)
	if len(sessions) != 1 {
		t.Fatalf("%+v", sessions)
	}
	s := sessions[0]
	if s.Scope != "takt-agent-claude-4242.scope" || len(s.Procs) != 2 {
		t.Fatalf("%+v", s)
	}
	if p := s.Procs[0]; p.PID != 600 || p.MemMB != 3222 || p.Command != "ruby bin/minitest-queue" {
		t.Errorf("biggest %+v", p)
	}
	if p := s.Procs[1]; p.PID != 601 || p.Command != "ruby worker" {
		t.Errorf("next %+v", p)
	}
}

// Each running job's own pressure, by id, for its row.
func TestJobsMemPressureByJob(t *testing.T) {
	a, b, anon := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b"), filepath.Join(t.TempDir(), "c")
	writePSI(t, a, 33, 20)
	writePSI(t, b, 0.4, 0)
	writePSI(t, anon, 50, 40)
	addRunningJobCgroupFor(a, "job-a")
	addRunningJobCgroupFor(b, "job-b")
	addRunningJobCgroup(anon)
	t.Cleanup(func() { dropRunningJobCgroup(a); dropRunningJobCgroup(b); dropRunningJobCgroup(anon) })
	got := jobsMemPressure()
	if len(got) != 1 || got["job-a"] != 33 {
		t.Fatalf("%v", got)
	}
}
