package coord

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// A job asking for a GPU capability nobody offers says which, and what
// would change that.
func TestWaitReasonNamesTheGPUCapability(t *testing.T) {
	now := time.Now()
	ms := []model.MachineStatus{
		{Machine: model.Machine{Name: "workstation", OS: "linux", Cores: 24, MemTotalMB: 61440, MemAvailMB: 40000, Online: true,
			Features: []string{"linux"}, Docker: &model.DockerEngine{},
			GPUs: []model.GPU{{Vendor: "nvidia", Driver: "nvidia", Model: "NVIDIA GeForce RTX 3090", MemMB: 24576}}}},
		{Machine: model.Machine{Name: "gpubox", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true,
			Features: []string{"linux"}, Docker: &model.DockerEngine{GPU: true},
			GPUs: []model.GPU{{Vendor: "amd", Driver: "amdgpu", Model: "AMD Radeon RX 570", Caps: []string{"vulkan", "opengl"}}}}},
	}
	usage := map[string]sched.MachineUsage{}
	for feat, want := range map[string]string{
		"cuda":  "needs cuda: workstation's Docker can't use its GPU yet (see the note on workstation)",
		"vaapi": "needs vaapi: no machine has it",
	} {
		j := model.Job{ID: "j", Priority: model.PriorityCheck, Needs: model.Needs{Cores: 1, MemMB: 1024, Features: []string{feat}}}
		if got := explainWaitReason(j, ms, usage, "", nil, false, now); got != want {
			t.Errorf("%s: %q, want %q", feat, got, want)
		}
	}
}
