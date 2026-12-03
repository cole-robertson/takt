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

// ModuleRoots are where a Linux distribution keeps its kernels' module
// trees (/lib is a link to /usr/lib on most current ones).
var ModuleRoots = []string{"/lib/modules", "/usr/lib/modules"}

// StaleKernel says whether the running kernel was replaced by an update
// the machine hasn't rebooted into: its module tree is gone while another
// kernel's is there. Docker can't load the modules it needs then, and
// only a reboot helps. It returns the running and installed releases.
func StaleKernel() (running, installed string, stale bool) {
	rel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return "", "", false
	}
	running = strings.TrimSpace(string(rel))
	installed, stale = StaleKernelIn(running, ModuleRoots)
	return running, installed, stale
}

// StaleKernelIn is StaleKernel for kernel release rel, given the module
// roots: the other installed releases, comma-separated, when rel has no
// module tree in any root and some other kernel has one.
func StaleKernelIn(rel string, roots []string) (string, bool) {
	if rel == "" {
		return "", false
	}
	seen := map[string]bool{}
	var others []string
	for _, root := range roots {
		if _, err := os.Stat(filepath.Join(root, rel)); err == nil {
			return "", false
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			n := e.Name()
			if seen[n] || !kernelTree(filepath.Join(root, n)) {
				continue
			}
			seen[n] = true
			others = append(others, n)
		}
	}
	if len(others) == 0 {
		return "", false
	}
	return strings.Join(others, ", "), true
}

// kernelTree says whether dir is a kernel's module tree, not a stray
// directory beside them (Arch's extramodules-*).
func kernelTree(dir string) bool {
	for _, f := range []string{"modules.dep", "kernel"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			return true
		}
	}
	return false
}
