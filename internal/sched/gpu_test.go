package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// gpuFleet is workstation with its RTX 3090 before Docker got the NVIDIA runtime,
// and gpubox with an RX 570: Mesa's capabilities, no ROCm (Polaris), and a
// stale NVIDIA runtime from the card that moved away.
func gpuFleet() []model.Machine {
	return []model.Machine{
		{Name: "workstation", OS: "linux", Cores: 24, MemTotalMB: 65536, MemAvailMB: 40000, Online: true,
			Features: []string{"linux", "docker"},
			Docker:   &model.DockerEngine{CPUs: 24, MemMB: 60000},
			GPUs:     []model.GPU{{Vendor: "nvidia", Driver: "nvidia", Model: "NVIDIA GeForce RTX 3090", MemMB: 24576}}},
		{Name: "gpubox", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true,
			Features: []string{"linux", "docker", "vaapi", "vulkan", "opengl"},
			Docker:   &model.DockerEngine{CPUs: 12, MemMB: 31000, GPU: true},
			GPUs: []model.GPU{{Vendor: "amd", Driver: "amdgpu", Model: "AMD Radeon RX 570", Target: "gfx803", MemMB: 4096,
				Caps: []string{"vaapi", "vulkan", "opengl"}}}},
	}
}

func TestGPUWaitReasonsNameTheCapability(t *testing.T) {
	fleet := gpuFleet()
	for _, c := range []struct {
		feats []string
		want  string
	}{
		{[]string{"cuda"}, "needs cuda: workstation's Docker can't use its GPU yet (see the note on workstation)"},
		{[]string{"gpu"}, "needs cuda: workstation's Docker can't use its GPU yet (see the note on workstation)"},
		{[]string{"rocm"}, "needs rocm: no machine has it"},
		{[]string{"linux", "metal"}, "needs metal: no machine has it"},
	} {
		got, ok := GPUCapWait(fleet, c.feats)
		if !ok || got != c.want {
			t.Errorf("%v: %q, want %q", c.feats, got, c.want)
		}
	}
	if got, ok := GPUCapWait(fleet, []string{"vaapi"}); ok {
		t.Errorf("gpubox has vaapi, yet %q", got)
	}

	// Per machine, workstation says what it needs.
	now := time.Now()
	j := model.Job{ID: "j", Needs: model.Needs{Cores: 1, MemMB: 1024, Features: []string{"cuda"}}}
	if got := ExplainRefusal(fleet[0], MachineUsage{}, j, j.Needs, now); !strings.Contains(got, "needs cuda: workstation's Docker can't use its GPU yet") {
		t.Errorf("workstation: %q", got)
	}
	if got := ExplainRefusal(fleet[1], MachineUsage{}, j, j.Needs, now); got != "missing feature cuda" {
		t.Errorf("gpubox: %q", got)
	}
}

func TestDevcontainerGPUMeansCudaNotJustTheRuntime(t *testing.T) {
	// gpubox's Docker still has the NVIDIA runtime, but no NVIDIA card: a
	// hostRequirements.gpu job must not go there.
	fleet := gpuFleet()
	now := time.Now()
	j := model.Job{ID: "j", Priority: model.PriorityCheck, State: model.StateQueued, CreatedAt: now,
		Container: &model.Container{Image: "nvidia/cuda", GPU: true}, Needs: model.Needs{Cores: 1, MemMB: 1024}}
	if acts := Plan(Snapshot{Now: now, Machines: fleet, Queued: []model.Job{j}}); len(acts) != 0 {
		t.Fatalf("placed without cuda anywhere: %+v", acts)
	}
	if got := ExplainRefusal(fleet[1], MachineUsage{}, j, j.Needs, now); got != "needs cuda: no NVIDIA GPU here" {
		t.Errorf("gpubox: %q", got)
	}
	// Once workstation's Docker has the runtime, workstation advertises cuda and takes it.
	fleet[0].Docker.GPU = true
	fleet[0].Features = append(fleet[0].Features, "cuda", "nvenc")
	acts := Plan(Snapshot{Now: now, Machines: fleet, Queued: []model.Job{j}})
	if len(acts) != 1 || acts[0].Machine != "workstation" {
		t.Fatalf("want workstation, got %+v", acts)
	}
}

func TestGPUMemoryCountsOnlyTheCardsWithTheCapability(t *testing.T) {
	m := model.Machine{GPUs: []model.GPU{
		{Vendor: "nvidia", Driver: "nvidia", MemMB: 24576, Caps: []string{"cuda", "nvenc", "vulkan", "opengl"}},
		{Vendor: "amd", Driver: "amdgpu", MemMB: 4096, Caps: []string{"vaapi", "vulkan", "opengl"}},
	}}
	for _, c := range []struct {
		feats []string
		want  int
	}{
		{nil, 28672},
		{[]string{"cuda"}, 24576},
		{[]string{"gpu"}, 24576},
		{[]string{"vaapi"}, 4096},
		{[]string{"vulkan"}, 28672},
		{[]string{"rocm"}, 0},
		{[]string{"linux"}, 28672},
	} {
		if got := m.TotalGPUMemMB(c.feats...); got != c.want {
			t.Errorf("%v: %d, want %d", c.feats, got, c.want)
		}
	}
	// A worker from before capabilities: its NVIDIA card still means cuda.
	old := model.Machine{GPUs: []model.GPU{{Vendor: "nvidia", MemMB: 24576}}}
	if got := old.TotalGPUMemMB("cuda"); got != 24576 {
		t.Errorf("old worker: %d", got)
	}
}

func TestPlainGPUFeatureIsCuda(t *testing.T) {
	m := model.Machine{Features: []string{"cuda"}}
	if !m.HasFeature("gpu") {
		t.Fatal("a job asking gpu should fit a machine with cuda")
	}
	old := model.Machine{Features: []string{"gpu"}}
	if !old.HasFeature("cuda") || !old.HasFeature("gpu") {
		t.Fatal("a worker from before advertised gpu: it means cuda")
	}
	if (model.Machine{Features: []string{"vaapi"}}).HasFeature("gpu") {
		t.Fatal("gpu must not match an AMD card's vaapi")
	}
	got, aliased := model.CanonicalFeatures([]string{"gpu", "linux", "cuda"})
	if !aliased || strings.Join(got, ",") != "cuda,linux" {
		t.Fatalf("%v %v", got, aliased)
	}
	if _, aliased := model.CanonicalFeatures([]string{"cuda"}); aliased {
		t.Fatal("cuda is no alias")
	}
}
