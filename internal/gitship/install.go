package gitship

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// lookPath and macDeveloperDir stand in for the machine in tests.
var (
	lookPath        = exec.LookPath
	macDeveloperDir = func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "xcode-select", "-p").Output()
		return strings.TrimSpace(string(out)), err
	}
)

// Installed says whether this machine can run git. On a Mac, /usr/bin/git
// is a stub until Apple's Command Line Tools (or Xcode) are there, and
// running it opens Apple's installer, so it asks xcode-select instead.
func Installed() bool {
	return installed(runtime.GOOS)
}

func installed(goos string) bool {
	if !findGit(goos) {
		return false
	}
	path, err := lookPath("git")
	if err != nil {
		return false
	}
	if goos != "darwin" || path != "/usr/bin/git" {
		return true
	}
	dir, err := macDeveloperDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "usr", "bin", "git"))
	return err == nil
}

// InstallCommand is the command that installs git on this machine.
func InstallCommand() string {
	release, _ := os.ReadFile("/etc/os-release")
	return InstallCommandFor(runtime.GOOS, string(release))
}

// WindowsInstallCommand installs Git for Windows from winget's own source
// (a new Windows' Microsoft Store source often fails, and winget then
// refuses to pick one): for the whole machine when Takt runs for it, since
// Takt's own account must find it, else for the person alone.
func WindowsInstallCommand(system bool) string {
	if system {
		return "in PowerShell as administrator: winget install --id Git.Git -e --scope machine --source winget"
	}
	return "winget install --id Git.Git -e --scope user --source winget"
}

// InstallCommandFor is the command that installs git on goos, given
// /etc/os-release's text on Linux, or each family's when it can't tell.
func InstallCommandFor(goos, release string) string {
	switch goos {
	case "darwin":
		return "xcode-select --install (Apple's Command Line Tools), or brew install git"
	case "windows":
		_, system := paths.SystemInstall()
		return WindowsInstallCommand(system)
	}
	const (
		arch   = "sudo pacman -Syu --needed git"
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
