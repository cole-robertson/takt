package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// writePSI gives the cgroup at dir a memory.pressure reading some avg10 and avg60.
func writePSI(t *testing.T, dir string, avg10, avg60 float64) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("some avg10=%.2f avg60=%.2f avg300=0.00 total=1\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=1\n", avg10, avg60)
	if err := os.WriteFile(filepath.Join(dir, "memory.pressure"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeCgroupTree is flow's tree as it was: a container job in
// takt.slice/takt-containers.slice stalled at its 2 GB cap (33%), which
// the host's PSI showed as 32%, while nothing else waited.
func fakeCgroupTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writePSI(t, filepath.Join(root, "init.scope"), 0, 0)
	writePSI(t, filepath.Join(root, "system.slice"), 0.3, 0.2)
	writePSI(t, filepath.Join(root, "system.slice", "sshd.service"), 0.3, 0.2)
	writePSI(t, filepath.Join(root, "takt.slice"), 33, 31)
	writePSI(t, filepath.Join(root, "takt.slice", ContainersSlice), 33, 31)
	writePSI(t, filepath.Join(root, "takt.slice", ContainersSlice, "docker-abc.scope"), 33, 31)
	user := filepath.Join(root, "user.slice", "user-1000.slice", "user@1000.service")
	writePSI(t, filepath.Join(root, "user.slice"), 0.1, 0)
	writePSI(t, filepath.Join(root, "user.slice", "user-1000.slice"), 0.1, 0)
	writePSI(t, user, 0.1, 0)
	writePSI(t, filepath.Join(user, "app.slice"), 0.1, 0)
	writePSI(t, filepath.Join(user, "takt.slice"), 5, 2)
	writePSI(t, filepath.Join(user, "takt.slice", "takt-agents.slice"), 0.2, 0)
	writePSI(t, filepath.Join(user, "takt.slice", "takt-jobs.slice"), 5, 2)
	return root
}

func TestReadPSI(t *testing.T) {
	dir := t.TempDir()
	writePSI(t, dir, 33.12, 21.5)
	avg10, avg60, ok := readPSI(filepath.Join(dir, "memory.pressure"))
	if !ok || avg10 != 33.12 || avg60 != 21.5 {
		t.Fatalf("got %v %v %v", avg10, avg60, ok)
	}
	if _, _, ok := readPSI(filepath.Join(dir, "gone")); ok {
		t.Fatal("a missing file reads")
	}
}

func TestPressureOutsideJobsLeavesAJobStalledAtItsCapOut(t *testing.T) {
	root := fakeCgroupTree(t)
	outside, jobs, ok := splitMemPressure(root, 32)
	if !ok {
		t.Fatal("no cgroup tree read")
	}
	// takt-agents.slice, user@1000.service's app.slice and system.slice are
	// read; takt.slice itself only holds the container slice, the user's
	// takt.slice holds takt-jobs.slice, so neither counts as outside.
	if outside != 0.3 {
		t.Fatalf("outside jobs %.2f, want 0.3 (system.slice)", outside)
	}
	if jobs != 33 {
		t.Fatalf("jobs %.2f, want 33", jobs)
	}
}

func TestPressureOutsideJobsSeesTheMachineUnderPressure(t *testing.T) {
	root := fakeCgroupTree(t)
	// The desktop waits for memory too: the machine is short of it.
	writePSI(t, filepath.Join(root, "user.slice", "user-1000.slice", "user@1000.service", "app.slice"), 25, 20)
	outside, _, _ := splitMemPressure(root, 40)
	if outside != 25 {
		t.Fatalf("outside jobs %.2f, want 25", outside)
	}
	// Never more than the host's own figure.
	if outside, _, _ := splitMemPressure(root, 12); outside != 12 {
		t.Fatalf("outside jobs %.2f, above the host's 12", outside)
	}
}

func TestPressureOutsideJobsSkipsARunningJobsOwnCgroup(t *testing.T) {
	root := fakeCgroupTree(t)
	// Docker's cgroupfs driver: the job's container sits in system.slice.
	job := filepath.Join(root, "system.slice", "docker-def.scope")
	writePSI(t, job, 40, 30)
	writePSI(t, filepath.Join(root, "system.slice"), 40, 30) // a parent counts its children's stalls
	if outside, _, _ := splitMemPressure(root, 40); outside != 40 {
		t.Fatalf("an unknown container counts as the machine's: got %.2f, want 40", outside)
	}
	addRunningJobCgroup(job)
	t.Cleanup(func() { dropRunningJobCgroup(job) })
	outside, jobs, _ := splitMemPressure(root, 40)
	if outside != 0.3 || jobs != 40 {
		t.Fatalf("outside %.2f jobs %.2f, want 0.3 and 40", outside, jobs)
	}
}

func TestPressureWithoutACgroupTreeIsTheHosts(t *testing.T) {
	outside, jobs, ok := splitMemPressure(filepath.Join(t.TempDir(), "none"), 7)
	if ok || outside != 7 || jobs != 0 {
		t.Fatalf("got %v %v %v, want the host's 7", outside, jobs, ok)
	}
	// A tree with no job slices yet: the host's figure is the machine's.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("memory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if outside, jobs, ok := splitMemPressure(root, 7); !ok || outside != 7 || jobs != 0 {
		t.Fatalf("got %v %v %v, want the host's 7", outside, jobs, ok)
	}
}
