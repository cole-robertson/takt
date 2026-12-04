package worker

import (
	"os/exec"
	"runtime"
	"strings"
	"sync"

	"takt.now/takt/internal/model"
)

// A Mac runs every job in a VM: container jobs in its Linux VM, macOS jobs
// each in a macOS VM. A Mac that can't start VMs at all (a macOS VM itself,
// where the host gives it no nested virtualization) downloaded tens of GB
// of images and took container jobs that ended "the VM didn't answer
// within 4 minutes". macOS says whether its Hypervisor framework works
// here (kern.hv_support); where it doesn't, the Mac downloads no image,
// offers no VM jobs, and its card says why.

var (
	vmSupportOnce sync.Once
	vmSupportWhy  string
)

// sysctlValue reads one sysctl, "" when it can't.
var sysctlValue = func(name string) string {
	out, err := exec.Command("sysctl", "-n", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// vmsUnsupported says why this Mac can't start VMs, "" when it can (or
// isn't a Mac, or can't tell).
func vmsUnsupported() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	vmSupportOnce.Do(func() { vmSupportWhy = vmsUnsupportedFrom(sysctlValue) })
	return vmSupportWhy
}

func vmsUnsupportedFrom(sysctl func(string) string) string {
	if sysctl("kern.hv_support") != "0" {
		return "" // 1, or unreadable: never turn VMs off on a guess
	}
	if sysctl("kern.hv_vmm_present") == "1" {
		return "it is itself a virtual machine, and its host gives it no nested virtualization"
	}
	return "macOS says its Hypervisor framework isn't available here"
}

// vmsUnsupportedItem is the card's note on a Mac that can't run VMs.
func vmsUnsupportedItem() (model.ReadyItem, bool) {
	why := vmsUnsupported()
	if why == "" {
		return model.ReadyItem{}, false
	}
	return model.ReadyItem{What: model.VMsUnsupportedWhat, Detail: why + ", so it runs no container or macOS jobs, only --here jobs", Info: true}, true
}
