package coord

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// What a machine runs besides containers is a setting of its own, like
// auto-sleep: Windows VMs (off unless someone turns them on: the image is
// 25 GB and a build takes an hour), and on a Mac macOS VMs and the Linux VM
// its container jobs run in (both on unless turned off). The coordinator
// decides with it: a machine with a capability off is offered no such jobs
// whatever its worker advertises, and isn't handed the Windows image. Its
// worker learns the setting too, so it stops downloading and building, and
// deletes its Windows image when Windows VMs go off.

// capabilityKeys are the settings, by their JSON names.
var capabilityKeys = []string{"windows_vms", "macos_vms", "linux_vm"}

func capabilityLabel(key string) string {
	switch key {
	case "windows_vms":
		return "Windows VMs"
	case "macos_vms":
		return "macOS VMs"
	case "linux_vm":
		return "the Linux VM for containers"
	}
	return ""
}

func setCapability(m *model.Machine, key string, on bool) {
	switch key {
	case "windows_vms":
		m.WindowsVMs = &on
	case "macos_vms":
		m.MacOSVMs = &on
	case "linux_vm":
		m.LinuxVM = &on
	}
}

// SetCapabilityFrom turns one of a machine's capabilities (windows_vms,
// macos_vms, linux_vm) on or off and logs who asked, as SetAutoSleepFrom
// does. Turning one on that the machine can't have says why.
func (c *Coordinator) SetCapabilityFrom(name, key string, on bool, from string) error {
	label := capabilityLabel(key)
	if label == "" {
		return fmt.Errorf("no setting %q (one of %s)", key, strings.Join(capabilityKeys, ", "))
	}
	m, ok, err := c.store.GetMachine(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no machine named %q", name)
	}
	if m.EphemeralJob != "" {
		return fmt.Errorf("%s is a Windows job's own VM; it has no settings", name)
	}
	if why := m.CapabilityWhyNot(key); on && why != "" {
		return fmt.Errorf("%s can't run %s: %s", name, label, why)
	}
	changed := m.CapabilityOn(key) != on
	if changed {
		state := "off"
		if on {
			state = "on"
		}
		if from == "" {
			from = "an API call"
		}
		fmt.Fprintf(os.Stderr, "takt: %s %s for %s, from %s\n", label, state, name, from)
	}
	setCapability(&m, key, on)
	maskCapabilities(&m)
	if err := c.store.UpsertMachine(m); err != nil {
		return err
	}
	if key == "windows_vms" && !on {
		c.releaseWindowsLease(name)
	}
	c.triggerTick()
	go c.applyCapabilities(name, changed && on)
	return nil
}

// maskCapabilities takes off m what its settings turn off, so the scheduler
// offers it no such jobs whatever its worker advertises (a worker older than
// the settings, or one that hasn't heard yet).
// It says whether it took anything off.
func maskCapabilities(m *model.Machine) bool {
	var drop []string
	if m.OS == "linux" && !m.WindowsVMsOn() {
		drop = append(drop, "windows", "windows-vm")
	}
	if m.OS == "darwin" && !m.MacOSVMsOn() {
		drop = append(drop, "macos-vm", "macos-vm-xcode")
	}
	if m.OS == "darwin" && !m.LinuxVMOn() {
		drop = append(drop, "linux-vm", "docker")
	}
	changed := m.Docker != nil && m.OS == "darwin" && !m.LinuxVMOn()
	if changed {
		m.Docker = nil
	}
	if len(drop) == 0 {
		return changed
	}
	kept := slices.DeleteFunc(slices.Clone(m.Features), func(f string) bool { return slices.Contains(drop, f) })
	changed = changed || len(kept) != len(m.Features)
	m.Features = kept
	return changed
}

// migrateWindowsVMs decides Windows VMs once for a machine from before the
// setting: on when it already has a Windows image (it advertises Windows
// VMs), so the fleet keeps the image it built; off everywhere else, which
// stops the downloads still going and deletes what they left. It says
// whether it decided.
func migrateWindowsVMs(m *model.Machine) bool {
	if m.WindowsVMs != nil || m.EphemeralJob != "" {
		return false
	}
	on := m.OS == "linux" && m.HasFeature("windows-vm")
	m.WindowsVMs = &on
	if on {
		fmt.Fprintf(os.Stderr, "takt: Windows VMs on for %s, which has a Windows image (machines from before the setting keep their image)\n", m.Name)
	}
	return true
}

// settleCapabilities runs on each fresh probe of m: it decides Windows VMs
// for a machine from before the setting and masks what is off.
func settleCapabilities(m *model.Machine) {
	migrateWindowsVMs(m)
	maskCapabilities(m)
}

// migrateCapabilities decides Windows VMs, when the coordinator starts, for
// every machine from before the setting, from what its last probe said:
// that was its old worker's, which advertised a ready Windows image.
func (c *Coordinator) migrateCapabilities() {
	ms, err := c.store.ListMachines()
	if err != nil {
		return
	}
	for _, m := range ms {
		migrated := migrateWindowsVMs(&m)
		if masked := maskCapabilities(&m); migrated || masked {
			_ = c.store.UpsertMachine(m)
		}
	}
}

// releaseWindowsLease frees the Windows image build lease when name holds
// it, so another machine with Windows VMs on can build.
func (c *Coordinator) releaseWindowsLease(name string) {
	l := c.leases()
	l.mu.Lock()
	defer l.mu.Unlock()
	changed := false
	for _, lease := range l.all {
		if lease.Holder == name {
			lease.Holder, lease.Detail, lease.Percent = "", "", 0
			changed = true
		}
	}
	if changed {
		l.save()
	}
}

// CapabilitiesApplyTimeout bounds how long the coordinator waits for a
// worker to take its settings (deleting a Windows image takes a moment).
var CapabilitiesApplyTimeout = 2 * time.Minute

// workerCapabilities is what a machine's worker is told.
func workerCapabilities(m model.Machine) worker.Capabilities {
	win, mac, lin := m.WindowsVMsOn(), m.MacOSVMsOn(), m.LinuxVMOn()
	return worker.Capabilities{WindowsVMs: &win, MacOSVMs: &mac, LinuxVM: &lin}
}

// applyCapabilities tells name's worker its settings, at once after a
// change and again each time it connects (it may have missed one). When
// something was turned on, it probes the machine again so the scheduler sees
// what it now offers.
func (c *Coordinator) applyCapabilities(name string, probe bool) {
	m, ok, _ := c.store.GetMachine(name)
	if !ok || m.EphemeralJob != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), CapabilitiesApplyTimeout)
	defer cancel()
	fn := c.capabilitiesFn
	if fn == nil {
		fn = c.applyCapabilitiesOn
	}
	if err := fn(ctx, m, workerCapabilities(m)); err != nil {
		if !errors.Is(err, errNotConnected) {
			fmt.Fprintf(os.Stderr, "takt: %s settings: %v\n", name, err)
		}
		return
	}
	if probe && c.capabilitiesFn == nil {
		_, _ = c.CheckAgain(name)
	}
}

// applyCapabilitiesOn applies caps on m: in this process for the
// coordinator's own machine, over the link for a joined one. A worker older
// than the settings refuses the command; the coordinator's masking keeps
// it from Windows jobs and the image lease until it updates.
func (c *Coordinator) applyCapabilitiesOn(ctx context.Context, m model.Machine, caps worker.Capabilities) error {
	if m.SSHHost == "local" {
		for _, l := range worker.ApplyCapabilities(caps) {
			fmt.Fprintf(os.Stderr, "takt: %s: %s\n", m.Name, l)
		}
		return nil
	}
	if c.hub == nil || !c.hub.Connected(m.Name) {
		return errNotConnected
	}
	var stdout, stderr strings.Builder
	code, err := c.hub.Exec(ctx, m.Name, append([]string{"capabilities"}, caps.Args()...), nil, &stdout, &stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("takt worker capabilities exited %d: %s", code, strings.TrimSpace(stderr.String()))
	}
	for _, l := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if l != "" {
			fmt.Fprintf(os.Stderr, "takt: %s: %s\n", m.Name, l)
		}
	}
	return nil
}

// applyLocalCapabilities tells the coordinator's own machine its settings
// when the coordinator starts; joined machines get theirs as they connect.
func (c *Coordinator) applyLocalCapabilities() {
	ms, err := c.store.ListMachines()
	if err != nil {
		return
	}
	for _, m := range ms {
		if m.SSHHost == "local" {
			c.applyCapabilities(m.Name, false)
		}
	}
}

// anyWindowsVMsOn says whether some machine has Windows VMs on.
func anyWindowsVMsOn(ms []model.Machine) bool {
	for _, m := range ms {
		if m.WindowsVMsOn() {
			return true
		}
	}
	return false
}
