package gitship

import (
	"strings"
	"testing"
)

// A machine without git is told the one command that installs it there.
func TestInstallCommandForEachSystem(t *testing.T) {
	for _, c := range []struct{ goos, release, want string }{
		{"linux", "NAME=\"Fedora Linux\"\nID=fedora\n", "sudo dnf install git"},
		{"linux", "ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n", "sudo dnf install git"},
		{"linux", "ID=debian\n", "sudo apt update && sudo apt install git"},
		{"linux", "ID=ubuntu\nID_LIKE=debian\n", "sudo apt update && sudo apt install git"},
		{"linux", "ID=arch\n", "sudo pacman -Syu --needed git"},
		{"linux", "ID=endeavouros\nID_LIKE=arch\n", "sudo pacman -Syu --needed git"},
		{"linux", "ID=alpine\n", "sudo apk add git"},
		{"linux", "ID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n", "sudo zypper install git"},
		{"darwin", "", "xcode-select --install (Apple's Command Line Tools), or brew install git"},
		{"windows", "", "winget install --id Git.Git -e --scope user --source winget"},
	} {
		if got := InstallCommandFor(c.goos, c.release); got != c.want {
			t.Errorf("%s %q: %q, want %q", c.goos, c.release, got, c.want)
		}
	}
	// A distribution it doesn't know gets each family's.
	if got := InstallCommandFor("linux", "ID=gentoo\n"); !strings.Contains(got, "dnf") || !strings.Contains(got, "pacman") || !strings.Contains(got, "apt") {
		t.Errorf("unknown: %q", got)
	}
}
