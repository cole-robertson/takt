package sysinstall

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// MoveToUser moves a Mac's system install back to person's per-user
// install (sudo takt setup --user): macOS VMs run only from a login. The
// worker keeps its identity: its key, token and name, its settings, the
// coordinator's database when one ran here, the caches and Tart's images,
// all moved into the person's home by rename or an APFS clone (no copy).
// Then the system install goes (daemons, the takt account, its folders),
// and the caller installs the per-user LaunchAgents as the person. It
// stops before removing anything when a move fails, so nothing is lost.
// It says whether a coordinator ran here.
func MoveToUser(person string, out func(string)) (hadCoordinator bool, err error) {
	if os.Geteuid() != 0 {
		return false, ErrNeedAdmin
	}
	sys, ok := paths.SystemInstall()
	if !ok {
		return false, errors.New("Takt isn't installed for the whole machine here")
	}
	if person == "" || person == "root" {
		return false, errors.New("say whose Mac this is: run it with sudo from their login")
	}
	home, uid, gid, err := LookupPerson(person)
	if err != nil {
		return false, err
	}
	hadCoordinator = exists(DaemonPlistPath(CoordinatorLabel)) && WorkerOf(person) == ""

	moves := []struct{ src, dst, what string }{
		// The state holds the worker's config too: a Mac's per-user config
		// folder is its Application Support.
		{sys.State, filepath.Join(home, "Library", "Application Support", "takt"), "state"},
		{sys.Cache, filepath.Join(home, "Library", "Caches", "takt"), "cache"},
		{filepath.Join(sys.Home, "builds"), filepath.Join(home, ".local", "share", "takt", "bin"), "builds"},
	}
	// 0. Nothing moves, and nothing stops, when a file both sides hold
	// would be lost: the person's folders may hold what Takt kept for them
	// while it ran for the whole machine (agents.json), which merges.
	for _, m := range moves {
		if !exists(m.src) || isEmptyDir(m.src) || !exists(m.dst) {
			continue
		}
		if c := mergeConflicts(m.src, m.dst, personFolderRules); len(c) > 0 {
			return hadCoordinator, conflictError(m.dst, c)
		}
	}

	// 1. The daemons stop, and the Linux VM with them.
	for _, label := range []string{WorkerLabel, CoordinatorLabel} {
		_ = exec.Command("launchctl", "bootout", "system/"+label).Run()
	}
	if tart := filepath.Join(sys.Home, ".local", "bin", "tart"); exists(tart) {
		_ = exec.Command("sudo", "-n", "-u", sys.Account, "-H", tart, "stop", "takt-linux").Run()
	}
	time.Sleep(2 * time.Second)

	for _, m := range moves {
		if !exists(m.src) || isEmptyDir(m.src) {
			continue
		}
		if err := mergeMove(m.src, m.dst, personFolderRules); err != nil {
			return hadCoordinator, fmt.Errorf("moving the %s back: %w (the daemons are stopped and nothing was removed: sudo launchctl bootstrap system %s starts the worker again)", m.what, err, DaemonPlistPath(WorkerLabel))
		}
		_ = os.Remove(filepath.Join(m.dst, "coord.sock"))
		out("moved " + m.src + " -> " + m.dst)
	}
	// 2. Tart's images and Takt's VMs.
	if src := filepath.Join(sys.Home, ".tart"); exists(src) {
		dst := filepath.Join(home, ".tart")
		parts := []string{""}
		if exists(dst) {
			parts = []string{filepath.Join("cache", "OCIs")}
			if vms, err := os.ReadDir(filepath.Join(src, "vms")); err == nil {
				for _, v := range vms {
					parts = append(parts, filepath.Join("vms", v.Name()))
				}
			}
		}
		for _, part := range parts {
			from, to := filepath.Join(src, part), filepath.Join(dst, part)
			if !exists(from) || (part != "" && exists(to)) {
				continue
			}
			if part == "cache/OCIs" && exists(to) {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(to), 0o755)
			if err := cloneMove(from, to); err != nil {
				return hadCoordinator, fmt.Errorf("moving Tart's images back: %w (nothing was removed)", err)
			}
		}
		_ = rebaseSymlinks(dst, src, dst)
		out("moved " + src + " -> " + dst)
	}
	// 3. Tart itself, when the person has none, and the program.
	if !personHasTart(home) {
		if app := filepath.Join(sys.Bin, "tart.app"); exists(app) {
			apps := filepath.Join(home, "Applications")
			_ = os.MkdirAll(apps, 0o755)
			if err := cloneCopy(app, filepath.Join(apps, "tart.app")); err == nil {
				_ = os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o755)
				_ = os.Symlink(filepath.Join(apps, "tart.app", "Contents", "MacOS", "tart"), filepath.Join(home, ".local", "bin", "tart"))
				_ = chownTree(filepath.Join(apps, "tart.app"), uid, gid)
				_ = os.Lchown(filepath.Join(home, ".local", "bin", "tart"), uid, gid)
			}
		}
	}
	prog := filepath.Join(home, ".local", "bin", "takt")
	_ = os.MkdirAll(filepath.Dir(prog), 0o755)
	_ = os.Remove(prog) // the link to the system program
	if err := cloneCopy(filepath.Join(sys.Bin, "takt"), prog); err != nil {
		return hadCoordinator, fmt.Errorf("copying takt to %s: %w", prog, err)
	}
	for _, p := range []string{filepath.Join(home, "Library", "Application Support", "takt"), filepath.Join(home, "Library", "Caches", "takt"),
		filepath.Join(home, ".local", "share", "takt"), filepath.Join(home, ".tart"), filepath.Join(home, ".local", "bin")} {
		if exists(p) {
			_ = chownTree(p, uid, gid)
		}
	}
	_ = os.Chmod(filepath.Join(home, "Library", "Application Support", "takt"), 0o700)

	// 4. The system install goes: daemons, rules, folders, the account.
	if err := Uninstall(false, out); err != nil {
		return hadCoordinator, err
	}
	paths.ReloadSystem()
	return hadCoordinator, nil
}

func personHasTart(home string) bool {
	for _, p := range []string{filepath.Join(home, ".local", "bin", "tart"), "/opt/homebrew/bin/tart", "/usr/local/bin/tart"} {
		if exists(p) {
			return true
		}
	}
	return false
}

// cloneMove moves src to dst: a rename on one volume, else an APFS clone
// (cp -c: no data copied) and src removed.
func cloneMove(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if !isCrossDevice(err) {
		return err
	}
	if err := cloneCopy(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	return os.RemoveAll(src)
}

// cloneCopy copies src to dst by APFS clones.
func cloneCopy(src, dst string) error {
	if out, err := exec.Command("cp", "-c", "-R", "-p", src, dst).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(lastLine(string(out))))
	}
	return nil
}
