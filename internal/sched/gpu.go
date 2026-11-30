package sched

import (
	"fmt"

	"takt.now/takt/internal/model"
)

// GPUCapMissing says why m doesn't offer the GPU capability c when there is
// something to do about it here: an NVIDIA card whose Docker has no NVIDIA
// runtime yet (its readiness note has the command). It is "" when m simply
// has no GPU that can do c, or c isn't a GPU capability.
func GPUCapMissing(m model.Machine, c string) string {
	c = model.GPUCapability(c)
	if c != "cuda" && c != "nvenc" {
		return ""
	}
	if m.OS != "linux" || (m.Docker != nil && m.Docker.GPU) {
		return ""
	}
	for _, g := range m.GPUs {
		if g.Vendor == "nvidia" {
			return fmt.Sprintf("%s's Docker can't use its GPU yet (see the note on %s)", m.Name, m.Name)
		}
	}
	return ""
}

// GPUCapWait words why a job asking for a GPU capability waits when no
// machine offers it: "needs vaapi: no machine has it", or the fix one
// machine needs first. ok is false when some machine has every GPU
// capability the job asks for, so the reason lies elsewhere.
func GPUCapWait(machines []model.Machine, features []string) (string, bool) {
	for _, f := range features {
		c := model.GPUCapability(f)
		if !model.IsGPUCapability(c) {
			continue
		}
		has := false
		for _, m := range machines {
			if m.HasFeature(c) {
				has = true
				break
			}
		}
		if has {
			continue
		}
		for _, m := range machines {
			if why := GPUCapMissing(m, c); why != "" {
				return "needs " + c + ": " + why, true
			}
		}
		return "needs " + c + ": no machine has it", true
	}
	return "", false
}
