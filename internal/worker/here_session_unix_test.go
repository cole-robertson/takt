//go:build !windows

package worker

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// A --here job run as its person carries its session's variables to
// here-shell as a word of its own, never through systemd-run's or sudo's
// environment.
func TestHereSessionTravelsAsAnArgument(t *testing.T) {
	session, rest := splitSession([]string{"WAYLAND_DISPLAY=wayland-1", "FOO=bar", "XDG_RUNTIME_DIR=/run/user/1000"})
	if !slices.Equal(session, []string{"WAYLAND_DISPLAY=wayland-1", "XDG_RUNTIME_DIR=/run/user/1000"}) || !slices.Equal(rest, []string{"FOO=bar"}) {
		t.Fatalf("session %q, rest %q", session, rest)
	}
	got := shellArgv("make", "ann", "/home/ann/w", session)
	if len(got) != 13 || strings.Contains(got[12], "$") {
		t.Fatalf("argv %q", got)
	}
	if plain := shellArgv("make", "ann", "/home/ann/w", nil); len(plain) != 12 {
		t.Fatalf("no session, no word: %q", plain)
	}
}

// here-shell gives the job the session it was handed, over whatever its
// own environment says, even when sudo passed on nothing else.
func TestHereShellReceivesSession(t *testing.T) {
	if os.Getenv("TAKT_HERE_SHELL_HELPER") == "1" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Exit(runHereShell(args))
	}
	session := []string{
		"WAYLAND_DISPLAY=wayland-1",
		"HYPRLAND_INSTANCE_SIGNATURE=abc_123",
		"XDG_RUNTIME_DIR=/run/user/4242",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/4242/bus",
		"PATH=/evil", // not a session variable: dropped
	}
	argv := shellArgv(`printf '%s|%s|%s|%s|%s\n' "$WAYLAND_DISPLAY" "$HYPRLAND_INSTANCE_SIGNATURE" "$XDG_RUNTIME_DIR" "$DBUS_SESSION_BUS_ADDRESS" "$PATH"`, "ann", t.TempDir(), session)
	// argv is sudo ... -- <exe> worker here-shell --env-stdin <dir> <cmd> <session>.
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestHereShellReceivesSession$", "--"}, argv[9:]...)...)
	// An environment as sudo's env_reset leaves it, with a stale display.
	cmd.Env = []string{"TAKT_HERE_SHELL_HELPER=1", "HOME=/nonexistent", "WAYLAND_DISPLAY=stale", "DBUS_SESSION_BUS_ADDRESS=unix:path=/worker/bus"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("here-shell: %v: %s", err, out)
	}
	fields := strings.Split(strings.TrimSpace(string(out)), "|")
	if len(fields) != 5 || fields[0] != "wayland-1" || fields[1] != "abc_123" || fields[2] != "/run/user/4242" || fields[3] != "unix:path=/run/user/4242/bus" || strings.Contains(fields[4], "/evil") {
		t.Fatalf("job saw %q", out)
	}
}

// Without a session, here-shell still sets the person's own runtime
// directory and drops the worker's bus, as before.
func TestHereEnvSessionWins(t *testing.T) {
	env := hereEnv([]string{"PATH=/usr/bin", "DISPLAY=:9", "XDG_RUNTIME_DIR=/run/user/999"}, "/home/ann", os.Getuid(),
		[]string{"DISPLAY=:0", "XDG_RUNTIME_DIR=/run/user/1000"})
	var display, runtime []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "DISPLAY="); ok {
			display = append(display, v)
		}
		if v, ok := strings.CutPrefix(kv, "XDG_RUNTIME_DIR="); ok {
			runtime = append(runtime, v)
		}
	}
	if !slices.Equal(display, []string{":0"}) || !slices.Equal(runtime, []string{"/run/user/1000"}) {
		t.Fatalf("env %q", env)
	}
}

// The job's environment reaches here-shell on its input, not through sudo
// (sudo-rs ignores -E): its variables win over sudo's, the person's HOME
// and PATH stay theirs, and the job itself reads no input.
func TestHereShellReadsJobEnvFromInput(t *testing.T) {
	if os.Getenv("TAKT_HERE_SHELL_HELPER") == "1" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Exit(runHereShell(args))
	}
	argv := shellArgv(`printf '%s|%s|%s|%s|' "$TAKT_JOB_ID" "$SECRET" "$LANG" "$HOME"; case $PATH in *worker-bin*) echo worker-path ;; *) echo own-path ;; esac; cat`, "ann", t.TempDir(), nil)
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestHereShellReadsJobEnvFromInput$", "--"}, argv[9:]...)...)
	// sudo's environment for the person: HOME is theirs.
	cmd.Env = []string{"TAKT_HERE_SHELL_HELPER=1", "HOME=/home/ann", "LANG=C", "PATH=/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader(string(hereEnvInput([]string{"TAKT_JOB_ID=j1", "SECRET=a b=c", "LANG=C.UTF-8", "HOME=/var/lib/takt", "PATH=/worker-bin", "SUDO_USER=x"})))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("here-shell: %v: %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "j1|a b=c|C.UTF-8|/home/ann|own-path" {
		t.Fatalf("job saw %q", got)
	}
}

func TestHereEnvInputLeavesThePersonsOwn(t *testing.T) {
	in := string(hereEnvInput([]string{"A=1", "HOME=/x", "USER=takt", "PATH=/p", "SUDO_UID=1", "B=2=3", "broken"}))
	if in != "A=1\x00B=2=3\x00" {
		t.Fatalf("input %q", in)
	}
	got := withJobEnv([]string{"HOME=/home/ann", "A=old", "C=3"}, []byte(in))
	if !slices.Equal(got, []string{"HOME=/home/ann", "C=3", "A=1", "B=2=3"}) {
		t.Fatalf("env %q", got)
	}
}
