//go:build linux

package sysinstall

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

func fakeNetfilter(t *testing.T, missing [][]string, osr string, failing ...string) (*[]string, *bytes.Buffer, Options) {
	t.Helper()
	oldM, oldK, oldO, oldR := netfilterMissing, kernelRelease, osRelease, runRoot
	t.Cleanup(func() { netfilterMissing, kernelRelease, osRelease, runRoot = oldM, oldK, oldO, oldR })
	calls := 0
	netfilterMissing = func() []string {
		m := missing[min(calls, len(missing)-1)]
		calls++
		return m
	}
	kernelRelease = func() string { return "6.12.0-1.el10.x86_64" }
	osRelease = func() string { return osr }
	var ran []string
	runRoot = func(name string, args ...string) error {
		line := strings.Join(append([]string{name}, args...), " ")
		ran = append(ran, line)
		for _, f := range failing {
			if strings.HasPrefix(line, f) {
				return errors.New("refused")
			}
		}
		return nil
	}
	var out bytes.Buffer
	return &ran, &out, Options{Out: &out}
}

const alma = "ID=\"almalinux\"\nID_LIKE=\"rhel centos fedora\"\n"

// On a RHEL-family machine whose kernel lacks Docker's netfilter modules,
// takt setup installs the running kernel's module packages, loads them and
// starts Docker again, saying so.
func TestEnsureDockerNetfilterInstallsOnRHEL(t *testing.T) {
	ran, out, o := fakeNetfilter(t, [][]string{{"xt_addrtype", "nft_compat"}, nil}, alma)
	if notes := ensureDockerNetfilter(o); notes != nil {
		t.Fatalf("notes %q", notes)
	}
	want := []string{
		"dnf install -y kernel-modules-6.12.0-1.el10.x86_64 kernel-modules-extra-6.12.0-1.el10.x86_64",
		"modprobe xt_addrtype", "modprobe nft_compat", "systemctl reset-failed docker.service", "systemctl restart docker",
	}
	if !slices.Equal(*ran, want) {
		t.Fatalf("ran %q", *ran)
	}
	if s := out.String(); !strings.Contains(s, "lacks xt_addrtype, nft_compat; installing kernel-modules-6.12.0-1.el10.x86_64") || !strings.Contains(s, "started Docker again") {
		t.Fatalf("said %q", s)
	}
}

func TestEnsureDockerNetfilterOtherwise(t *testing.T) {
	ran, _, o := fakeNetfilter(t, [][]string{nil}, alma)
	if notes := ensureDockerNetfilter(o); notes != nil || len(*ran) != 0 {
		t.Fatalf("nothing missing: %q %q", notes, *ran)
	}
	ran, _, o = fakeNetfilter(t, [][]string{{"xt_addrtype"}}, "ID=debian\n")
	if notes := ensureDockerNetfilter(o); len(notes) != 1 || len(*ran) != 0 || !strings.Contains(notes[0], "kernel modules package") {
		t.Fatalf("not RHEL: %q %q", notes, *ran)
	}
	ran, _, o = fakeNetfilter(t, [][]string{{"xt_addrtype"}}, alma, "dnf")
	if notes := ensureDockerNetfilter(o); len(notes) != 1 || !strings.Contains(notes[0], "Fix: sudo dnf install kernel-modules-") || len(*ran) != 1 {
		t.Fatalf("dnf failed: %q %q", notes, *ran)
	}
	_, _, o = fakeNetfilter(t, [][]string{{"xt_addrtype"}, {"xt_addrtype"}}, alma)
	if notes := ensureDockerNetfilter(o); len(notes) != 1 || !strings.Contains(notes[0], "reboot") {
		t.Fatalf("still missing: %q", notes)
	}
}
