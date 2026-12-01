package model

import (
	"slices"
	"testing"
)

func TestTakeHereSession(t *testing.T) {
	session := map[string]string{
		"WAYLAND_DISPLAY":             "wayland-1",
		"HYPRLAND_INSTANCE_SIGNATURE": "abc",
		"XDG_RUNTIME_DIR":             "/run/user/1000",
		"DISPLAY":                     "", // set but empty: not passed on
		"HOME":                        "/home/ann",
	}
	lookup := func(k string) (string, bool) { v, ok := session[k]; return v, ok }

	// Only the variables that are set (and none outside the list), and an
	// explicit --env keeps its value.
	j := Job{Here: true, Env: []string{"WAYLAND_DISPLAY=wayland-9", "FOO=bar"}}
	j.TakeHereSession(lookup)
	want := []string{"WAYLAND_DISPLAY=wayland-9", "FOO=bar", "XDG_RUNTIME_DIR=/run/user/1000", "HYPRLAND_INSTANCE_SIGNATURE=abc"}
	if !slices.Equal(j.Env, want) {
		t.Fatalf("here env %q, want %q", j.Env, want)
	}

	// A job that runs anywhere else gets none of them.
	other := Job{Env: []string{"FOO=bar"}}
	other.TakeHereSession(lookup)
	if !slices.Equal(other.Env, []string{"FOO=bar"}) {
		t.Fatalf("non-here env %q", other.Env)
	}
}
