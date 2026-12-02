//go:build linux

package sysinstall

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"takt.now/takt/internal/dockernet"
)

// Docker's bridge needs netfilter modules a minimal kernel package leaves
// out (AlmaLinux's cloud image: kernel-core alone), and without them
// dockerd doesn't start (internal/dockernet). takt setup, as root, brings
// them on a RHEL-family machine; elsewhere it says how.

// netfilterMissing, kernelRelease, osRelease and runRoot are what
// ensureDockerNetfilter asks the machine; tests replace them.
var (
	netfilterMissing = dockernet.Missing
	kernelRelease    = func() string {
		b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
		return strings.TrimSpace(string(b))
	}
	osRelease = func() string {
		b, _ := os.ReadFile("/etc/os-release")
		return string(b)
	}
	runRoot = func(name string, args ...string) error {
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, lastLine(string(out)))
		}
		return nil
	}
)

// ensureDockerNetfilter gets the running kernel the modules Docker's
// bridge needs, where Docker is installed and they are missing: on a
// RHEL-family machine it installs the kernel's module packages, loads
// them and starts Docker again, saying so; elsewhere, or when that fails,
// it returns a note with the command.
func ensureDockerNetfilter(o Options) (notes []string) {
	missing := netfilterMissing()
	if len(missing) == 0 {
		return nil
	}
	rel := kernelRelease()
	rhel := dockernet.RHELFamily(osRelease())
	why := fmt.Sprintf("Docker can't start its bridge network: the running kernel (%s) lacks %s", rel, strings.Join(missing, ", "))
	if !rhel {
		return []string{why + ". Fix: " + dockernet.Fix(rel, false)}
	}
	pkgs := dockernet.Packages(rel)
	o.printf("%s; installing %s", why, strings.Join(pkgs, " "))
	if err := runRoot("dnf", append([]string{"install", "-y"}, pkgs...)...); err != nil {
		return []string{fmt.Sprintf("%s, and installing them failed (%v). Fix: %s", why, err, dockernet.Fix(rel, true))}
	}
	for _, m := range missing {
		_ = runRoot("modprobe", m)
	}
	if still := netfilterMissing(); len(still) > 0 {
		return []string{fmt.Sprintf("installed %s, but the kernel still lacks %s: reboot, then sudo systemctl restart docker", strings.Join(pkgs, " "), strings.Join(still, ", "))}
	}
	// Docker failed over and over before: systemd refuses to start it again
	// ("Start request repeated too quickly") until that is forgotten.
	_ = runRoot("systemctl", "reset-failed", "docker.service")
	if err := runRoot("systemctl", "restart", "docker"); err != nil {
		return []string{fmt.Sprintf("installed %s, but Docker didn't start (%v): see journalctl -u docker", strings.Join(pkgs, " "), err)}
	}
	o.printf("installed %s and started Docker again", strings.Join(pkgs, " "))
	return nil
}
