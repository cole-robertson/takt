package coord

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// A Windows job waiting for a host to build its image says so, with how far
// the build is; with no machine that has Windows VMs on, how to turn them on.
func TestWaitReasonForAWindowsJobNamesTheImageBuild(t *testing.T) {
	on := true
	ms := []model.MachineStatus{
		{Machine: model.Machine{Name: "workstation", OS: "linux", WindowsVMs: &on, Cores: 24, MemTotalMB: 61440, MemAvailMB: 40000, Online: true,
			Features: []string{"linux", "kvm"}, Docker: &model.DockerEngine{},
			Readiness: []model.ReadyItem{{What: "Windows image", Detail: "downloading Windows 34% of 7.7 GB", Percent: 34}}}},
	}
	j := model.Job{ID: "j", Priority: model.PriorityCheck, SnapshotRef: "x", WorkDir: "/w", Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}}}
	want := "needs windows: workstation is building its Windows image (34%)"
	if got := explainWaitReason(j, ms, map[string]sched.MachineUsage{}, "", nil, false, time.Now()); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	// With Windows VMs off everywhere, it says how to turn them on.
	ms[0].WindowsVMs = nil
	if got := explainWaitReason(j, ms, map[string]sched.MachineUsage{}, "", nil, false, time.Now()); got != sched.WindowsVMsOff {
		t.Fatalf("none on: %q", got)
	}
}
