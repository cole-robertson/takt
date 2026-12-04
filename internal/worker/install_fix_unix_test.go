//go:build !windows

package worker

import (
	"strings"
	"testing"

	"takt.now/takt/internal/distro"
	"takt.now/takt/internal/power"
)

// A fix that installs a package, on a machine whose family it can't tell,
// says how on each family a worker runs:
// Arch (pacman), Fedora (dnf) and Debian or Ubuntu (apt). Arch's upgrades
// the system with it: a partial upgrade (-S alone) fails on a mirror that
// has moved on.
func TestInstallFixesCoverEveryDistributionFamily(t *testing.T) {
	for name, fix := range map[string]string{
		"docker":  DockerInstall(""),
		"buildx":  BuildxMissing("").Fix,
		"ethtool": power.EthtoolInstall,
	} {
		for _, pm := range []string{"pacman -Syu --needed", "dnf install", "apt install"} {
			if !strings.Contains(fix, pm) {
				t.Errorf("%s fix lacks %q: %s", name, pm, fix)
			}
		}
	}
}

// On a family it knows, the Docker fix is that family's one line, with its
// own package names: Debian 13's Compose is docker-compose, Ubuntu's
// docker-compose-v2.
func TestDockerFixNamesOnlyThisFamily(t *testing.T) {
	for family, want := range map[string]string{
		distro.Arch:   "sudo pacman -Syu --needed docker docker-compose docker-buildx",
		distro.Fedora: "sudo dnf install moby-engine docker-compose docker-buildx",
		distro.Debian: "sudo apt update && sudo apt install docker.io docker-compose docker-buildx",
		distro.Ubuntu: "sudo apt update && sudo apt install docker.io docker-compose-v2 docker-buildx",
	} {
		fix := DockerNotInstalled(family, "", false).Fix
		if !strings.HasPrefix(fix, want+", then") {
			t.Errorf("%s: %q, want it to start with %q", family, fix, want)
		}
		for _, other := range []string{"Arch:", "Fedora:", "Debian:", "Ubuntu:"} {
			if strings.Contains(fix, other) {
				t.Errorf("%s: names other families: %q", family, fix)
			}
		}
	}
	if fix := BuildxMissing(distro.Debian).Fix; fix != "sudo apt update && sudo apt install docker-buildx" {
		t.Errorf("buildx on Debian: %q", fix)
	}
}

// The restart that picks up the docker group is the install's own: a
// per-user install's user services, a whole-machine install's worker.
func TestDockerFixRestartsWhatThisInstallRuns(t *testing.T) {
	user := DockerNotInstalled(distro.Arch, "", false).Fix
	if !strings.Contains(user, "usermod -aG docker $USER") || !strings.Contains(user, "systemctl restart user@$(id -u)") {
		t.Errorf("per-user install: %q", user)
	}
	system := DockerNotInstalled(distro.Arch, "takt", false).Fix
	if !strings.HasSuffix(system, "sudo usermod -aG docker takt && sudo systemctl restart takt-worker") || strings.Contains(system, "user@") || strings.Contains(system, "reboot") {
		t.Errorf("whole-machine install: %q", system)
	}
	// The install made group docker and put takt in it: Docker installed
	// later is its to use at once, with nothing to restart.
	if fix := DockerNotInstalled(distro.Fedora, "takt", true).Fix; !strings.HasSuffix(fix, ", then sudo systemctl enable --now docker") {
		t.Errorf("whole-machine install, takt in group docker: %q", fix)
	}
	if item, _ := DockerProblem("permission denied", true, "takt", true); item.Fix != "sudo systemctl restart takt-worker" {
		t.Errorf("whole-machine install, in the group: %q", item.Fix)
	}
	if item, _ := DockerProblem("permission denied", false, "takt", true); item.Fix != "sudo usermod -aG docker takt && sudo systemctl restart takt-worker" {
		t.Errorf("whole-machine install, not in the group: %q", item.Fix)
	}
	if item, _ := winHostItem(winHostCheck{User: "takt", System: true}); item.Fix != "sudo usermod -aG kvm takt && sudo systemctl restart takt-worker" {
		t.Errorf("kvm on a whole-machine install: %q", item.Fix)
	}
}
