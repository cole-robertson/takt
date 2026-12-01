package main

import "testing"

// How takt becomes an administrator: what TAKT_ELEVATE says, else on a
// terminal with both it asks (sudo first), else whichever is there.
func TestElevation(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	both := func(n string) string { return "/usr/bin/" + n }
	onlyPkexec := func(n string) string {
		if n == "pkexec" {
			return "/usr/bin/pkexec"
		}
		return ""
	}
	none := func(string) string { return "" }
	answer := func(a string) func(string) string { return func(string) string { return a } }
	for _, tc := range []struct {
		name     string
		terminal bool
		want     string
		look     func(string) string
		ask      string
		got      string
	}{
		{"asked, sudo by default", true, "", both, "", "/usr/bin/sudo"},
		{"asked, the window", true, "", both, "2", "/usr/bin/pkexec"},
		{"TAKT_ELEVATE", true, "pkexec", both, "1", "/usr/bin/pkexec"},
		{"only pkexec, a terminal", true, "", onlyPkexec, "", "/usr/bin/pkexec"},
		{"only pkexec, no terminal or desktop", false, "", onlyPkexec, "", ""},
		{"neither", true, "", none, "", ""},
	} {
		if got := elevation(tc.terminal, tc.want, tc.look, answer(tc.ask)); got != tc.got {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.got)
		}
	}
}
