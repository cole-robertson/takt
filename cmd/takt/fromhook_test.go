package main

import "testing"

// A command the hook moved into a job says so in its first line, once.
func TestFromHookLine(t *testing.T) {
	cases := map[string]string{
		"command":           "takt: ran this as Takt job 20261203-1 (the Takt hook moved it out of your session; `takt logs 20261203-1` has the full log)",
		"pre-commit/commit": "takt: running the pre-commit checks as Takt job 20261203-1 (the Takt hook moved them out of your session); git commit follows if they pass, without running them again here",
		"pre-push/push":     "takt: running the pre-push checks as Takt job 20261203-1 (the Takt hook moved them out of your session); git push follows if they pass, without running them again here",
	}
	for what, want := range cases {
		if got := fromHookLine(what, "20261203-1"); got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
}
