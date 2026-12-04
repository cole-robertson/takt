package gitship

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Installed says whether this machine can run git. On a Mac, /usr/bin/git
// is a stub until Apple's Command Line Tools (or Xcode) are there, and
// running it opens Apple's installer, so it asks xcode-select instead.
func Installed() bool {
	path, err := exec.LookPath("git")
	if err != nil {
		return false
	}
	if runtime.GOOS != "darwin" || path != "/usr/bin/git" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "xcode-select", "-p").Run() == nil
}

// InstallCommand is the command that installs git on this machine.
func InstallCommand() string {
	release, _ := os.ReadFile("/etc/os-release")
	return InstallCommandFor(runtime.GOOS, string(release))
}

// InstallCommandFor is the command that installs git on goos, given
// /etc/os-release's text on Linux, or each family's when it can't tell.
func InstallCommandFor(goos, release string) string {
	switch goos {
	case "darwin":
		return "xcode-select --install (Apple's Command Line Tools), or brew install git"
	case "windows":
		return "winget install --id Git.Git -e --scope user"
	}
	const (
		arch   = "sudo pacman -S --needed git"
		fedora = "sudo dnf install git"
		debian = "sudo apt update && sudo apt install git"
		alpine = "sudo apk add git"
		suse   = "sudo zypper install git"
	)
	id := " "
	for _, line := range strings.Split(release, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && (k == "ID" || k == "ID_LIKE") {
			id += strings.Trim(v, `"'`) + " "
		}
	}
	switch {
	case strings.Contains(id, "fedora") || strings.Contains(id, "rhel") || strings.Contains(id, "centos"):
		return fedora
	case strings.Contains(id, "debian") || strings.Contains(id, "ubuntu"):
		return debian
	case strings.Contains(id, " arch "):
		return arch
	case strings.Contains(id, "alpine"):
		return alpine
	case strings.Contains(id, "suse"):
		return suse
	}
	return "Arch: " + arch + "; Fedora: " + fedora + "; Debian/Ubuntu: " + debian + "; Alpine: " + alpine
}
