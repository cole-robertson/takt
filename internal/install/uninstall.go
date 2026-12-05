package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/protect"
)

// Uninstall removes Takt from this machine for this user, on Linux and
// macOS: the coordinator's and the worker's services (and on Linux the
// takt slices), Takt's files (state, caches, config, the agent skills
// takt setup installed, the builds the coordinator serves), and exe when it
// lives in the user's home (a package manager's takt is its to remove).
// running says whether a coordinator still answers once the services are
// gone: a takt serve someone started by hand, which must stop first, since
// its files are what this removes. It returns what it removed and notes on
// what it left.
func Uninstall(exe string, running func() bool) (removed, notes []string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, err
	}
	switch runtime.GOOS {
	case "linux":
		if protect.HasSystemdUser() {
			_ = exec.Command("systemctl", "--user", "disable", "--now", "takt.service", "takt-worker.service").Run()
		}
	case "darwin":
		for _, label := range macLaunchAgents {
			_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), label)).Run()
		}
	default:
		return nil, nil, fmt.Errorf("takt uninstall runs on Linux and macOS; on Windows it prints the PowerShell line that removes Takt")
	}
	if running() {
		return nil, nil, fmt.Errorf("a coordinator still runs here (takt serve, started by hand): stop it, then run takt uninstall again")
	}

	agentsGone, agentNotes := RemoveAgents(home)
	removed = append(removed, agentsGone...)
	notes = append(notes, agentNotes...)

	var gone []string
	switch runtime.GOOS {
	case "linux":
		dir, _ := userUnitDir(home)
		for _, u := range []string{"takt.service", "takt-worker.service"} {
			gone = append(gone, filepath.Join(dir, u))
		}
		gone = append(gone, SliceUnits(home)...)
	case "darwin":
		for _, label := range macLaunchAgents {
			gone = append(gone, filepath.Join(home, "Library", "LaunchAgents", label+".plist"))
		}
		// Tart, when Takt's installer put it there for the Mac's VMs.
		if target, err := os.Readlink(filepath.Join(home, ".local", "bin", "tart")); err == nil && strings.HasPrefix(target, filepath.Join(home, "Applications", "tart.app")) {
			gone = append(gone, filepath.Join(home, ".local", "bin", "tart"), filepath.Join(home, "Applications", "tart.app"))
			if _, err := os.Stat(filepath.Join(home, ".tart")); err == nil {
				notes = append(notes, tartNote(diskUsageKB(filepath.Join(home, ".tart"))))
			}
		}
		for _, p := range RemoveShellPath(home) {
			removed = append(removed, "Takt's PATH line from "+p)
		}
	}
	gone = append(gone, ownDirs(home, &notes)...)
	for _, rel := range SkillTargets {
		gone = append(gone, filepath.Join(home, rel))
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		if inside(home, real) {
			gone = append(gone, real)
		} else {
			notes = append(notes, StaysNote(real))
		}
	}
	for _, p := range gone {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if err := removeTree(p); err != nil {
			notes = append(notes, fmt.Sprintf("couldn't remove %s: %v", p, err))
			continue
		}
		removed = append(removed, p)
	}
	for _, rel := range SkillTargets { // .claude/skills, if takt's was all it held
		_ = os.Remove(filepath.Dir(filepath.Join(home, rel)))
	}
	if runtime.GOOS == "linux" && protect.HasSystemdUser() {
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	}
	if _, err := exec.LookPath("docker"); err == nil {
		notes = append(notes, "the images Takt built for your projects stay in Docker: docker image prune -a removes those no container uses")
	}
	return removed, notes, nil
}

// RemoveOwnDirs removes Takt's state, caches, config and served builds
// (ownDirs), as a worker removed from its coordinator does, and says what
// it couldn't.
func RemoveOwnDirs() (notes []string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return []string{err.Error()}
	}
	for _, d := range ownDirs(home, &notes) {
		if err := removeTree(d); err != nil {
			if errors.Is(err, fs.ErrPermission) {
				notes = append(notes, fmt.Sprintf("couldn't remove %s: files a job's container made as root are in it; sudo rm -rf %s removes them", d, d))
				continue
			}
			notes = append(notes, fmt.Sprintf("couldn't remove %s: %v", d, err))
		}
	}
	return notes
}

// SliceUnits are the systemd user slices Takt writes on Linux (takt.slice,
// takt-agents.slice, takt-jobs.slice), in the user's unit directory.
func SliceUnits(home string) []string {
	dir, _ := userUnitDir(home)
	var out []string
	for _, u := range []string{"takt.slice", "takt-agents.slice", "takt-jobs.slice"} {
		out = append(out, filepath.Join(dir, u))
	}
	return out
}

// ownDirs are the directories that are Takt's alone: its state, its
// caches, its config and the builds the coordinator serves. A directory
// TAKT_STATE_DIR or TAKT_CACHE_DIR names is removed only when its name
// says it is Takt's, never a whole disk someone pointed Takt at.
func ownDirs(home string, notes *[]string) []string {
	cfg, err := os.UserConfigDir()
	if err != nil {
		cfg = filepath.Join(home, ".config")
	}
	dirs := []string{paths.DefaultCacheDir(), filepath.Join(home, ".local", "state", "takt"), filepath.Join(cfg, "takt"), filepath.Join(home, ".local", "share", "takt")}
	for _, d := range []string{paths.StateDir(), paths.CacheDir()} {
		if strings.Contains(strings.ToLower(filepath.Base(d)), "takt") {
			dirs = append(dirs, d)
		} else {
			*notes = append(*notes, d+" stays: TAKT_STATE_DIR or TAKT_CACHE_DIR points there; remove what Takt put in it yourself")
		}
	}
	return dirs
}

// inside says whether p is in dir.
// StaysNote says that the takt program at p stays after an uninstall, and
// how to remove it: with the package manager that installed it, or by hand
// from /usr/local/bin.
func StaysNote(p string) string {
	if how := RemoveCommand(p, ownedBy); how != "" {
		return p + " stays: " + how + " removes it"
	}
	return p + " stays: remove takt the way it was installed"
}

// resolveLinks follows a path's symbolic links: the filesystem's; tests
// replace it, so the takt on the machine running them doesn't count.
var resolveLinks = filepath.EvalSymlinks

// RemoveCommand is the command that removes the takt at p: the package
// manager's that owns it (owner says which, "" for none), Homebrew's, or
// rm for the release archive's in /usr/local/bin; "" when it can't tell.
func RemoveCommand(p string, owner func(string) string) string {
	real := p
	if r, err := resolveLinks(p); err == nil {
		real = r
	}
	if strings.Contains(real, "/Cellar/takt/") {
		return "brew uninstall takt"
	}
	switch owner(real) {
	case "dpkg":
		return "sudo apt remove takt"
	case "rpm":
		return "sudo dnf remove takt"
	case "zypper":
		return "sudo zypper remove takt"
	case "pacman":
		return "sudo pacman -R takt"
	}
	if real == "/usr/local/bin/takt" {
		return "sudo rm /usr/local/bin/takt"
	}
	return ""
}

// ownedBy is the package manager whose package holds the file p: dpkg,
// rpm (zypper where it manages rpm's packages, as on openSUSE) or pacman;
// "" for none.
func ownedBy(p string) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	for _, q := range [][]string{{"dpkg", "-S"}, {"rpm", "-qf"}, {"pacman", "-Qo"}} {
		if _, err := exec.LookPath(q[0]); err != nil {
			continue
		}
		if exec.Command(q[0], q[1], p).Run() == nil {
			if q[0] == "rpm" {
				_, zypper := exec.LookPath("zypper")
				_, dnf := exec.LookPath("dnf")
				if zypper == nil && dnf != nil {
					return "zypper"
				}
			}
			return q[0]
		}
	}
	return ""
}

func inside(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

// removeTree removes p and everything in it, read-only files and
// directories too (Go's module cache, git's objects).
func removeTree(p string) error {
	if err := os.RemoveAll(p); err == nil {
		return nil
	}
	_ = filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(q, 0o700)
		}
		return nil
	})
	return os.RemoveAll(p)
}

// userUnitDir is where systemd looks for this user's own units.
func userUnitDir(home string) (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(base) {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "systemd", "user"), nil
}

// WindowsUninstallLine is the PowerShell line that removes Takt from this
// Windows user: its Scheduled Tasks, its programs and files under
// %LOCALAPPDATA%\takt and %APPDATA%\takt, the agent skills takt setup
// installed, and its folder on the PATH. takt.exe touches no Scheduled
// Task itself (see windows.go), and can't delete the folder it runs from.
func WindowsUninstallLine(localAppData, appData, home string) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	dir := strings.TrimRight(localAppData, `\`) + `\takt`
	files := []string{q(dir), q(strings.TrimRight(appData, `\`) + `\takt`), q(strings.TrimRight(home, `\`) + `\.local\share\takt`)}
	for _, rel := range SkillTargets {
		files = append(files, q(strings.TrimRight(home, `\`)+`\`+strings.ReplaceAll(rel, "/", `\`)))
	}
	return `foreach ($t in 'takt-coordinator', 'takt-worker') { Stop-ScheduledTask -TaskName $t -ErrorAction SilentlyContinue; Unregister-ScheduledTask -TaskName $t -Confirm:$false -ErrorAction SilentlyContinue }; ` +
		`$d = ` + q(dir) + `; ` +
		`Get-Process takt, takt-worker -ErrorAction SilentlyContinue | Where-Object { $_.Path -like "$d\*" } | Stop-Process -Force; Start-Sleep 1; ` +
		`if (Get-Service -Name 'WSLService', 'LxssManager' -ErrorAction SilentlyContinue) { wsl.exe --unregister takt-linux 2>&1 | Out-Null; $global:LASTEXITCODE = 0 }; ` +
		`Remove-Item -Recurse -Force ` + strings.Join(files, ", ") + ` -ErrorAction SilentlyContinue; ` +
		`$k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true); $p = [string]$k.GetValue('Path', '', 'DoNotExpandEnvironmentNames'); ` +
		`$k.SetValue('Path', (@($p -split ';' | Where-Object { $_ -and $_.TrimEnd('\') -ne "$d\bin" }) -join ';'), 'ExpandString'); $k.Close(); ` +
		`[Environment]::SetEnvironmentVariable('TAKT_PATH_CHANGED', $null, 'User'); ` +
		`if (Test-Path $d) { Write-Host "takt: removed Takt, except $d (delete it once nothing runs from it)" } else { Write-Host 'takt: removed Takt from this machine' }`
}
