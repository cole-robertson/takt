//go:build !windows

package worker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"takt.now/takt/internal/paths"
)

// On a system install the worker runs as Takt's own account, but a --here
// job works in a person's checkout (a dev server they look at, a browser
// against their app), so it runs as that person: the owner of its working
// directory, when the install names them (paths.System.Users). The worker
// switches to them with sudo, which the installer allows for exactly those
// people (/etc/sudoers.d/takt); the job stays in the worker's scope, so its
// memory cap, accounting and stop work as for any job.

// hereRunAs is who a --here job in dir runs as: "" for the worker itself
// (a per-user install, or the worker's own files), else a person's name.
func hereRunAs(dir string) (string, error) {
	sys, ok := paths.SystemInstall()
	if !ok || dir == "" {
		return "", nil
	}
	// The person's home is often theirs alone (0700): the deepest folder
	// the worker can see says whose the checkout is.
	var sst *syscall.Stat_t
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if st, err := os.Stat(d); err == nil {
			sst, _ = st.Sys().(*syscall.Stat_t)
			break
		} else if !errors.Is(err, fs.ErrPermission) || d == filepath.Dir(d) {
			return "", nil // Exec says the directory is missing
		}
	}
	if sst == nil || int(sst.Uid) == os.Getuid() {
		return "", nil
	}
	uid := strconv.Itoa(int(sst.Uid))
	for _, name := range sys.Users {
		if out, err := exec.Command("id", "-u", name).Output(); err == nil && strings.TrimSpace(string(out)) == uid {
			return name, nil
		}
	}
	owner := uid
	if out, err := exec.Command("id", "-un", uid).Output(); err == nil {
		owner = strings.TrimSpace(string(out))
	}
	return "", fmt.Errorf("%s belongs to %s, who isn't one of Takt's people on this machine, so a --here job there has no one to run as (an administrator adds them: sudo takt system add-user %s)", dir, owner, owner)
}

// hereShell is the inner shell of a job run as another person: their own
// tool folders first, and their runtime directory, not the worker's.
const hereShell = `export PATH="$HOME/.local/bin:$HOME/.local/share/mise/shims:$HOME/.cargo/bin:$HOME/.nix-profile/bin:/usr/local/bin:/opt/homebrew/bin:$PATH"
unset DBUS_SESSION_BUS_ADDRESS
if [ -d "/run/user/$(id -u)" ]; then export XDG_RUNTIME_DIR="/run/user/$(id -u)"; else unset XDG_RUNTIME_DIR; fi
cd "$2" || exit 2
exec sh -c "$1"`

// shellArgv runs command with sh, as runAs when it names someone, in dir
// (which the worker may not enter itself).
func shellArgv(command, runAs, dir string) []string {
	if runAs == "" {
		return []string{"sh", "-c", command}
	}
	// -n: never ask for a password (the installer's rule lets the worker
	// in); -E keeps the job's environment, -H gives it their HOME.
	return []string{"sudo", "-n", "-E", "-H", "-u", runAs, "--", "sh", "-c", hereShell, "sh", command, dir}
}

// signalAsOwners sends sig to the processes (negative: process groups) the
// worker may not signal itself, as their owners, when the install lets the
// worker act as them (its people). Root's (sudo itself) end with their child.
func signalAsOwners(targets []int, sig syscall.Signal) {
	sys, ok := paths.SystemInstall()
	if !ok || len(targets) == 0 {
		return
	}
	byOwner := map[string][]string{}
	for _, t := range targets {
		pid := t
		if pid < 0 {
			pid = -pid
		}
		out, err := exec.Command("ps", "-o", "user=", "-p", strconv.Itoa(pid)).Output()
		owner := strings.TrimSpace(string(out))
		if err != nil || owner == "" || !slices.Contains(sys.Users, owner) {
			continue
		}
		byOwner[owner] = append(byOwner[owner], strconv.Itoa(t)) // -pgid for a group
	}
	for owner, args := range byOwner {
		_ = exec.Command("sudo", append([]string{"-n", "-u", owner, "--", "kill", "-" + strconv.Itoa(int(sig)), "--"}, args...)...).Run()
	}
}
