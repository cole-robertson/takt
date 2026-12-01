package model

import "strings"

// HereSessionEnv names the variables that tie a process to the graphical
// session it was started from: the display server, the person's runtime
// directory and session bus, and the compositor's own socket. A --here job
// is often --here because it needs that session (a render, a GUI fixture,
// a shell widget), so the client passes these on for --here jobs only: a
// job anywhere else runs in a container, a VM or on another machine, where
// they would name nothing (or something else).
var HereSessionEnv = []string{
	"DISPLAY",
	"WAYLAND_DISPLAY",
	"XAUTHORITY",
	"XDG_RUNTIME_DIR",
	"XDG_SESSION_TYPE",
	"XDG_CURRENT_DESKTOP",
	"XDG_SESSION_DESKTOP",
	"DBUS_SESSION_BUS_ADDRESS",
	"HYPRLAND_INSTANCE_SIGNATURE",
	"SWAYSOCK",
	"NIRI_SOCKET",
	"I3SOCK",
}

// IsHereSessionEnv reports whether kv (NAME=value) is one of HereSessionEnv.
func IsHereSessionEnv(kv string) bool {
	name, _, _ := strings.Cut(kv, "=")
	for _, n := range HereSessionEnv {
		if n == name {
			return true
		}
	}
	return false
}

// WithHereSession is env (a --here job's NAME=value pairs) with each
// HereSessionEnv variable lookup finds set and non-empty added; one env
// already names (an explicit --env) keeps its value.
func WithHereSession(env []string, lookup func(string) (string, bool)) []string {
	named := map[string]bool{}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		named[name] = true
	}
	for _, n := range HereSessionEnv {
		if named[n] {
			continue
		}
		if v, ok := lookup(n); ok && v != "" {
			env = append(env, n+"="+v)
		}
	}
	return env
}

// TakeHereSession gives a --here job the session variables lookup finds
// (WithHereSession); any other job is left as it is.
func (j *Job) TakeHereSession(lookup func(string) (string, bool)) {
	if j.Here {
		j.Env = WithHereSession(j.Env, lookup)
	}
}
