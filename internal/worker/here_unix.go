//go:build !windows

package worker

import (
	"encoding/base64"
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

// shellArgv runs command with sh, as runAs when it names someone, in dir
// (which the worker may not enter itself). As someone else it goes through
// sudo to this program's `worker here-shell`, which sets up their
// environment and runs the command: its words carry no "$", so nothing on
// the way (systemd-run expands "$" in a scope's command line from 254, and
// unescapes "$$" differently across versions) can change them.
func shellArgv(command, runAs, dir string) []string {
	if runAs == "" {
		return []string{"sh", "-c", command}
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "takt"
	}
	// -n: never ask for a password (the installer's rule lets the worker
	// in); -E keeps the job's environment, -H gives it their HOME.
	return []string{"sudo", "-n", "-E", "-H", "-u", runAs, "--", exe, "worker", "here-shell", dir,
		base64.RawURLEncoding.EncodeToString([]byte(command))}
}

// runHereShell is `takt worker here-shell <dir> <command, base64url>`, run
// as the person by sudo: their tool folders first on PATH, their runtime
// directory rather than the worker's, in dir, then sh -c the command.
func runHereShell(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: takt worker here-shell <dir> <command, base64url>")
		return 2
	}
	command, err := base64.RawURLEncoding.DecodeString(args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "takt worker here-shell:", err)
		return 2
	}
	if err := os.Chdir(args[0]); err != nil {
		fmt.Fprintln(os.Stderr, "takt worker here-shell:", err)
		return 2
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		sh = "/bin/sh"
	}
	return execShell(sh, string(command), hereEnv(os.Environ(), os.Getenv("HOME"), os.Getuid()))
}

// hereEnv is env for a job run as the person whose HOME is home: their
// tool folders first, their runtime directory, not the worker's bus.
func hereEnv(env []string, home string, uid int) []string {
	out := make([]string, 0, len(env)+2)
	path := os.Getenv("PATH")
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "PATH":
			path = v
			continue
		case "DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR":
			continue
		}
		out = append(out, kv)
	}
	var dirs []string
	if home != "" {
		for _, d := range []string{".local/bin", ".local/share/mise/shims", ".cargo/bin", ".nix-profile/bin"} {
			dirs = append(dirs, filepath.Join(home, d))
		}
	}
	dirs = append(dirs, "/usr/local/bin", "/opt/homebrew/bin")
	if path != "" {
		dirs = append(dirs, path)
	}
	out = append(out, "PATH="+strings.Join(dirs, ":"))
	if rt := fmt.Sprintf("/run/user/%d", uid); isDirPath(rt) {
		out = append(out, "XDG_RUNTIME_DIR="+rt)
	}
	return out
}

func isDirPath(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// execShell replaces this process with sh -c command.
func execShell(sh, command string, env []string) int {
	err := syscall.Exec(sh, []string{"sh", "-c", command}, env)
	fmt.Fprintln(os.Stderr, "takt worker here-shell:", err)
	return 127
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
