//go:build !windows

package worker

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A --here job that runs docker does its work in the engine's processes:
// the worker notes the client among the job's, so its run sizes nothing.
func TestTreeCapNotesAContainerClient(t *testing.T) {
	fakeProcs(t, []procEntry{{50, 1, 50}, {60, 50, 60}, {70, 1, 70}}, func() map[int]int64 { return map[int]int64{50: 1 << 10, 60: 12 << 10} })
	names := map[int]string{50: "bash", 60: "docker", 70: "podman"} // 70 isn't the job's
	procNames = func(pids []int) []string {
		var out []string
		for _, p := range pids {
			out = append(out, names[p])
		}
		return out
	}
	tc := &treeCap{root: 50, done: make(chan struct{}), kill: func(int, []int) {}}
	tc.sample()
	if !tc.ranContainers() {
		t.Fatal("docker in the job's tree went unnoticed")
	}

	names[60] = "make"
	tc = &treeCap{root: 50, done: make(chan struct{}), kill: func(int, []int) {}}
	tc.sample()
	if tc.ranContainers() {
		t.Fatal("another machine process's podman counted as the job's")
	}
	if (*treeCap)(nil).ranContainers() {
		t.Fatal("no watch, yet containers")
	}
}

func TestRunsContainerClientByName(t *testing.T) {
	old := procNames
	t.Cleanup(func() { procNames = old })
	for _, tc := range []struct {
		names []string
		want  bool
	}{
		{[]string{"bash", "docker"}, true},
		{[]string{"com.docker.cli"}, true},
		{[]string{"podman"}, true},
		{[]string{"dockerd", "containerd-shim"}, false}, // the engine's own, not a job's client
		{[]string{"bash", "ruby"}, false},
	} {
		procNames = func([]int) []string { return tc.names }
		if got := runsContainerClient([]int{1}); got != tc.want {
			t.Errorf("%v: %v", tc.names, got)
		}
	}
	if runsContainerClient(nil) {
		t.Error("no processes, yet a client")
	}
}

func TestCgroupPIDs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte("12\n34\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := cgroupPIDs(dir); !slices.Equal(got, []int{12, 34}) {
		t.Fatalf("got %v", got)
	}
	if cgroupPIDs("") != nil || cgroupPIDs(filepath.Join(dir, "gone")) != nil {
		t.Fatal("pids from no cgroup")
	}
}

// The real lookup names this test's own process.
func TestProcNamesOfThisProcess(t *testing.T) {
	names := procNames([]int{os.Getpid()})
	if len(names) != 1 || names[0] == "" {
		t.Fatalf("names %q", names)
	}
}
