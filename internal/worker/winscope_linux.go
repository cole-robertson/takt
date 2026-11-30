package worker

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// A VM's QEMU process is a child of the user's libvirt daemon, which runs
// wherever it was first started: Takt starts it in a unit of its own, but a
// person's or an agent's `virsh` may have started it first, and then every
// VM ran inside that terminal's or agent's scope (seen on chalk: a 4 GB
// Windows VM counted as an agent session, and would have died with it). So
// the worker moves each VM's QEMU into a scope of its own in
// takt-jobs.slice, capped at the VM's memory plus QEMU's overhead, wherever
// the daemon lives.

// vmScopeArgs are busctl's arguments to make scope adopt pid in
// takt-jobs.slice with memMB as its memory cap. desktop (the machine's
// Desktop mode) gives the scope the lowest CPU and IO weights.
func vmScopeArgs(scope string, pid, memMB int, desktop bool) []string {
	props := [][]string{
		{"PIDs", "au", "1", strconv.Itoa(pid)},
		{"Slice", "s", "takt-jobs.slice"},
		{"MemoryMax", "t", strconv.FormatUint(uint64(memMB)<<20, 10)},
		{"Description", "s", "Takt Windows VM " + strings.TrimSuffix(scope, ".scope")},
	}
	if desktop {
		props = append(props, []string{"CPUWeight", "t", "1"}, []string{"IOWeight", "t", "1"})
	}
	args := []string{"--user", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1",
		"org.freedesktop.systemd1.Manager", "StartTransientUnit", "ssa(sv)a(sa(sv))",
		scope, "fail", strconv.Itoa(len(props))}
	for _, p := range props {
		args = append(args, p...)
	}
	return append(args, "0")
}

// vmOverheadMB is what QEMU holds beyond the guest's memory.
const vmOverheadMB = 1024

// adoptVMScope moves the QEMU process of libvirt session domain name into
// takt-vm-<name>.scope. It is best effort: without systemd the VM stays
// with its daemon.
func adoptVMScope(name string, guestMB int, desktop bool) error {
	if !hasSystemdUser() {
		return nil
	}
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	raw, err := os.ReadFile(filepath.Join(rt, "libvirt", "qemu", "run", name+".pid"))
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return err
	}
	out, err := exec.Command("busctl", vmScopeArgs("takt-vm-"+name+".scope", pid, guestMB+vmOverheadMB, desktop)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("busctl: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
