// Package distro tells which Linux distribution family a machine runs,
// from /etc/os-release, and how that family installs packages, so a fix
// Takt prints names this machine's command rather than every family's.
package distro

import (
	"os"
	"strings"
)

// Families Takt knows how to install packages on.
const (
	Arch   = "arch"
	Fedora = "fedora" // and RHEL, CentOS and their rebuilds
	Debian = "debian"
	Ubuntu = "ubuntu" // Debian's tools, some package names its own
	Alpine = "alpine"
	SUSE   = "suse"
)

// Current is this machine's family, or "" when it can't tell.
func Current() string {
	release, _ := os.ReadFile("/etc/os-release")
	return Family(string(release))
}

// Family is the family /etc/os-release's text (release) names, or "".
func Family(release string) string {
	ids := " "
	for _, line := range strings.Split(release, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && (k == "ID" || k == "ID_LIKE") {
			ids += strings.Trim(v, `"'`) + " "
		}
	}
	switch {
	case strings.Contains(ids, " ubuntu "):
		return Ubuntu
	case strings.Contains(ids, "fedora") || strings.Contains(ids, "rhel") || strings.Contains(ids, "centos"):
		return Fedora
	case strings.Contains(ids, "debian"):
		return Debian
	case strings.Contains(ids, " arch "):
		return Arch
	case strings.Contains(ids, "alpine"):
		return Alpine
	case strings.Contains(ids, "suse"):
		return SUSE
	}
	return ""
}

// InstallCommand is the command that installs pkgs on family, or "" for
// a family it doesn't know. Arch's upgrades the system too: Arch doesn't
// support partial upgrades, and pacman -S alone fails once the mirror has
// moved on from the machine's package lists.
func InstallCommand(family string, pkgs ...string) string {
	p := strings.Join(pkgs, " ")
	switch family {
	case Arch:
		return "sudo pacman -Syu --needed " + p
	case Fedora:
		return "sudo dnf install " + p
	case Debian, Ubuntu:
		return "sudo apt update && sudo apt install " + p
	case Alpine:
		return "sudo apk add " + p
	case SUSE:
		return "sudo zypper install " + p
	}
	return ""
}
