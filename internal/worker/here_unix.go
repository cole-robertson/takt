//go:build !windows

package worker

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"takt.now/takt/internal/model"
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
// the way (sudo, or a systemd-run that expands them, see systemdrun) can
// change them. session (the job's model.HereSessionEnv pairs) goes as a
// word of its own too, so the job reaches the person's display and bus
// whatever sudo resets. The rest of the job's environment reaches
// here-shell on its standard input (hereEnvInput), never through sudo:
// sudo-rs (Ubuntu's sudo from 26.04) ignores -E, and older sudo-rs also
// --preserve-env.
func shellArgv(command, runAs, dir string, session []string) []string {
	if runAs == "" {
		return []string{"sh", "-c", command}
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "takt"
	}
	// -n: never ask for a password (the installer's rule lets the worker
	// in); -H gives it their HOME.
	argv := []string{"sudo", "-n", "-H", "-u", runAs, "--", exe, "worker", "here-shell", envOnStdin, dir,
		base64.RawURLEncoding.EncodeToString([]byte(command))}
	if len(session) > 0 {
		argv = append(argv, base64.RawURLEncoding.EncodeToString([]byte(strings.Join(session, "\x00"))))
	}
	return argv
}

// envOnStdin tells here-shell that the job's environment comes on its
// standard input.
const envOnStdin = "--env-stdin"

// hereEnvInput is what the worker writes to here-shell's standard input:
// env, NUL-separated, without what sudo sets for the person (their HOME,
// USER and the like, and PATH, which here-shell builds from sudo's).
func hereEnvInput(env []string) []byte {
	var b strings.Builder
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || strings.ContainsRune(kv, 0) || personsOwnEnv(k) {
			continue
		}
		b.WriteString(kv)
		b.WriteByte(0)
	}
	return []byte(b.String())
}

// personsOwnEnv is a variable sudo sets for the person a job runs as.
func personsOwnEnv(k string) bool {
	switch k {
	case "HOME", "USER", "LOGNAME", "SHELL", "MAIL", "PATH":
		return true
	}
	return strings.HasPrefix(k, "SUDO_")
}

// withJobEnv is sudo's environment for the person with the job's
// variables (from hereEnvInput) over it, the person's own kept.
func withJobEnv(base []string, input []byte) []string {
	job := map[string]string{}
	var order []string
	for _, kv := range strings.Split(string(input), "\x00") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || personsOwnEnv(k) {
			continue
		}
		if _, seen := job[k]; !seen {
			order = append(order, k)
		}
		job[k] = v // the last one wins, as in exec's environment
	}
	out := make([]string, 0, len(base)+len(order))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := job[k]; !ok {
			out = append(out, kv)
		}
	}
	for _, k := range order {
		out = append(out, k+"="+job[k])
	}
	return out
}

// splitSession splits a job's env into its session variables
// (model.HereSessionEnv) and the rest.
func splitSession(env []string) (session, rest []string) {
	for _, kv := range env {
		if model.IsHereSessionEnv(kv) {
			session = append(session, kv)
		} else {
			rest = append(rest, kv)
		}
	}
	return session, rest
}

// runHereShell is `takt worker here-shell [--env-stdin] <dir> <command, base64url>
// [<session NAME=value pairs, NUL-separated, base64url>]`, run as the person
// by sudo: their tool folders first on PATH, their runtime directory rather
// than the worker's, their session's display and bus when the job brought
// them, in dir, then sh -c the command.
func runHereShell(args []string) int {
	env := os.Environ()
	if len(args) > 0 && args[0] == envOnStdin {
		args = args[1:]
		input, err := io.ReadAll(io.LimitReader(os.Stdin, 64<<20))
		if err != nil {
			fmt.Fprintln(os.Stderr, "takt worker here-shell: reading the job's environment:", err)
			return 2
		}
		env = withJobEnv(env, input)
		// The job itself gets no input, as any job.
		if null, err := os.Open(os.DevNull); err == nil {
			_ = unix.Dup2(int(null.Fd()), 0)
			_ = null.Close()
		}
	}
	if len(args) != 2 && len(args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: takt worker here-shell [--env-stdin] <dir> <command, base64url> [<session env, base64url>]")
		return 2
	}
	command, err := base64.RawURLEncoding.DecodeString(args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "takt worker here-shell:", err)
		return 2
	}
	var session []string
	if len(args) == 3 {
		raw, err := base64.RawURLEncoding.DecodeString(args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, "takt worker here-shell:", err)
			return 2
		}
		for _, kv := range strings.Split(string(raw), "\x00") {
			if model.IsHereSessionEnv(kv) { // nothing else comes this way
				session = append(session, kv)
			}
		}
	}
	if err := os.Chdir(args[0]); err != nil {
		fmt.Fprintln(os.Stderr, "takt worker here-shell:", err)
		return 2
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		sh = "/bin/sh"
	}
	return execShell(sh, string(command), hereEnv(env, os.Getenv("HOME"), os.Getuid(), session))
}

// hereEnv is env for a job run as the person whose HOME is home: their
// tool folders first, their runtime directory, not the worker's bus, and
// session (their graphical session's variables, model.HereSessionEnv)
// over anything env says of those.
func hereEnv(env []string, home string, uid int, session []string) []string {
	out := make([]string, 0, len(env)+len(session)+2)
	path := os.Getenv("PATH")
	sessionRuntime := false
	for _, kv := range session {
		sessionRuntime = sessionRuntime || strings.HasPrefix(kv, "XDG_RUNTIME_DIR=")
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch {
		case k == "PATH":
			path = v
			continue
		case k == "DBUS_SESSION_BUS_ADDRESS", k == "XDG_RUNTIME_DIR":
			continue
		case len(session) > 0 && model.IsHereSessionEnv(kv):
			continue // the session's own value follows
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
	if rt := fmt.Sprintf("/run/user/%d", uid); isDirPath(rt) && !sessionRuntime {
		out = append(out, "XDG_RUNTIME_DIR="+rt)
	}
	return append(out, session...)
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
