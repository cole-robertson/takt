// Package dockernet says whether this machine's running kernel has the
// netfilter modules Docker's bridge network needs, and how to get them.
//
// Docker sets up its bridge with iptables, which on current distributions
// is iptables-nft: its matches and targets (addrtype, MASQUERADE,
// conntrack) are kernel modules reached through nft_compat. A minimal
// kernel package leaves them out: AlmaLinux 10's cloud image has
// kernel-core only, so dockerd fails at start ("failed to add jump rules
// to ipv4 NAT ... RULE_APPEND failed (No such file or directory): rule in
// chain PREROUTING") and no container runs. On RHEL and its rebuilds (and
// Fedora) they are in kernel-modules and kernel-modules-extra, which must
// match the running kernel: installing Docker may bring them for a newer
// kernel only, which helps from the next boot.
package dockernet

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// Needed are the modules Docker's bridge needs through iptables-nft.
var Needed = []string{"nft_compat", "xt_addrtype", "xt_MASQUERADE", "xt_conntrack", "br_netfilter"}

// Missing is which of Needed the running kernel neither has loaded nor
// built in nor can load; nil off Linux or where it can't tell.
func Missing() []string {
	rel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return nil
	}
	return MissingIn(strings.TrimSpace(string(rel)), "/sys/module", "/lib/modules", Needed)
}

// MissingIn is Missing for kernel release rel, given where loaded modules
// (sysModule) and the module trees (libModules) are.
func MissingIn(rel, sysModule, libModules string, need []string) []string {
	dir := filepath.Join(libModules, rel)
	if _, err := os.Stat(filepath.Join(dir, "modules.dep")); err != nil {
		return nil // no module tree to read (a container, a custom kernel): can't tell
	}
	have := map[string]bool{}
	for _, f := range []string{"modules.dep", "modules.builtin"} {
		readNames(filepath.Join(dir, f), have)
	}
	var missing []string
	for _, m := range need {
		n := norm(m)
		if have[n] {
			continue
		}
		if _, err := os.Stat(filepath.Join(sysModule, n)); err == nil {
			continue
		}
		missing = append(missing, m)
	}
	return missing
}

// readNames adds the module names a modules.dep or modules.builtin lists.
func readNames(path string, into map[string]bool) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64*1024), 1024*1024)
	for s.Scan() {
		p := s.Text()
		if i := strings.IndexByte(p, ':'); i >= 0 {
			p = p[:i]
		}
		base := filepath.Base(strings.TrimSpace(p))
		if i := strings.Index(base, ".ko"); i > 0 {
			into[norm(base[:i])] = true
		}
	}
}

// norm is a module's name as the kernel spells it in /sys/module.
func norm(m string) string { return strings.ReplaceAll(m, "-", "_") }

// RHELFamily says whether /etc/os-release (its text) is RHEL, a rebuild
// of it, or Fedora: where kernel-modules and kernel-modules-extra hold
// the modules.
func RHELFamily(osRelease string) bool {
	for _, line := range strings.Split(osRelease, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || (k != "ID" && k != "ID_LIKE") {
			continue
		}
		for _, id := range strings.Fields(strings.Trim(v, `"'`)) {
			switch id {
			case "rhel", "centos", "fedora":
				return true
			}
		}
	}
	return false
}

// Packages are the packages that bring the modules for kernel rel on a
// RHEL-family machine.
func Packages(rel string) []string {
	return []string{"kernel-modules-" + rel, "kernel-modules-extra-" + rel}
}

// Fix is the command that gets the missing modules for kernel rel and
// starts Docker again.
func Fix(rel string, rhel bool) string {
	if rhel {
		return "sudo dnf install " + strings.Join(Packages(rel), " ") + " && sudo systemctl reset-failed docker && sudo systemctl restart docker"
	}
	return "install your distribution's kernel modules package for the running kernel (" + rel + "), or reboot into a kernel that has them, then sudo systemctl reset-failed docker && sudo systemctl restart docker"
}
