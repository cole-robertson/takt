//go:build !windows

package worker

import (
	"strings"
	"testing"
)

// Docker that can't start for want of netfilter modules gets a card that
// says so and the command that brings them, not "start Docker".
func TestDockerNetfilterMissingCard(t *testing.T) {
	item := DockerNetfilterMissing([]string{"xt_addrtype", "nft_compat"}, "6.12.0-1.el10.x86_64", true)
	if !item.Blocking || !strings.Contains(item.Detail, "lacks the netfilter modules its bridge network needs (xt_addrtype, nft_compat)") ||
		item.Fix != "sudo dnf install kernel-modules-6.12.0-1.el10.x86_64 kernel-modules-extra-6.12.0-1.el10.x86_64 && sudo systemctl reset-failed docker && sudo systemctl restart docker" {
		t.Fatalf("%+v", item)
	}
}

// Docker on a kernel an update replaced gets "reboot", not the modules
// package advice: the modules for the running kernel are gone for good.
func TestDockerStaleKernelCard(t *testing.T) {
	item := DockerStaleKernel("6.17.9-arch1-1", "6.18.2-arch1-1")
	line := item.What + " " + item.Detail + ". " + item.Fix
	if !item.Blocking || line != "Docker can't start: the kernel was updated and this machine hasn't rebooted into it (running 6.17.9-arch1-1, installed 6.18.2-arch1-1). reboot it" {
		t.Fatalf("%q", line)
	}
}
