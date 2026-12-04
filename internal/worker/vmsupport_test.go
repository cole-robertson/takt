package worker

import (
	"strings"
	"testing"
)

// A Mac that is itself a VM, with no nested virtualization, can't start
// the Linux VM: it says so instead of downloading images and losing
// container jobs to a VM that never answers. Where macOS can't say, or
// says yes, VMs stay on.
func TestVMsUnsupported(t *testing.T) {
	read := func(vals map[string]string) func(string) string {
		return func(name string) string { return vals[name] }
	}
	if why := vmsUnsupportedFrom(read(map[string]string{"kern.hv_support": "1", "kern.hv_vmm_present": "1"})); why != "" {
		t.Errorf("nested virtualization: %q", why)
	}
	if why := vmsUnsupportedFrom(read(map[string]string{})); why != "" {
		t.Errorf("unreadable: %q", why)
	}
	if why := vmsUnsupportedFrom(read(map[string]string{"kern.hv_support": "0", "kern.hv_vmm_present": "1"})); !strings.Contains(why, "itself a virtual machine") {
		t.Errorf("a VM: %q", why)
	}
	if why := vmsUnsupportedFrom(read(map[string]string{"kern.hv_support": "0"})); !strings.Contains(why, "Hypervisor framework") {
		t.Errorf("no hypervisor: %q", why)
	}
}
