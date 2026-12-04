//go:build linux

package sysinstall

import (
	"errors"
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
)

func fakeACL(t *testing.T, release string, have bool, install func(string) error) *[]string {
	t.Helper()
	oldL, oldI, oldO := lookSetfacl, installACL, osRelease
	t.Cleanup(func() { lookSetfacl, installACL, osRelease = oldL, oldI, oldO })
	var tried []string
	lookSetfacl = func() bool { return have }
	osRelease = func() string { return release }
	installACL = func(family string) error {
		tried = append(tried, family)
		err := install(family)
		if err == nil {
			have = true
		}
		return err
	}
	return &tried
}

// The wizard said, twice and garbled, that setfacl wasn't installed. The
// install now installs acl with the sudo it has, and says nothing more.
func TestTheInstallInstallsACLWhenItIsMissing(t *testing.T) {
	tried := fakeACL(t, "ID=debian\n", false, func(string) error { return nil })
	sys := paths.System{Account: "takt", Users: []string{"newuser"}}
	var out strings.Builder
	if notes := ensureACL(Options{Out: &out}, sys); len(notes) != 0 {
		t.Fatalf("notes after installing acl: %q", notes)
	}
	if len(*tried) != 1 || (*tried)[0] != "debian" || !strings.Contains(out.String(), "installing acl") {
		t.Fatalf("tried %q, said %q", *tried, out.String())
	}
	// Join (the machine's own worker) grants again: nothing to say twice.
	if notes := GrantPeople(paths.System{Account: "takt"}); len(notes) != 0 {
		t.Fatalf("GrantPeople: %q", notes)
	}
}

// When it can't, it says so once, plainly, with this machine's command.
func TestWithoutACLTheInstallSaysOnceHowToGetIt(t *testing.T) {
	fakeACL(t, "ID=fedora\n", false, func(string) error { return errors.New("offline") })
	sys := paths.System{Account: "takt", Users: []string{"newuser"}}
	notes := ensureACL(Options{}, sys)
	if len(notes) != 1 || !strings.Contains(notes[0], "install acl (sudo dnf install acl)") || !strings.Contains(notes[0], "newuser can use Takt right away") {
		t.Fatalf("%q", notes)
	}
	for _, jargon := range []string{"deploy", "setfacl"} {
		if strings.Contains(notes[0], jargon) {
			t.Errorf("%q in %q", jargon, notes[0])
		}
	}
	if again := GrantPeople(sys); len(again) != 0 {
		t.Fatalf("said again by GrantPeople: %q", again)
	}
}

// With setfacl here, or nobody to grant, it installs nothing.
func TestACLHereInstallsNothing(t *testing.T) {
	tried := fakeACL(t, "ID=arch\n", true, func(string) error { return nil })
	if notes := ensureACL(Options{}, paths.System{Users: []string{"newuser"}}); len(notes) != 0 || len(*tried) != 0 {
		t.Fatalf("notes %q, tried %q", notes, *tried)
	}
	fakeACL(t, "ID=arch\n", false, func(string) error { return nil })
	if notes := ensureACL(Options{}, paths.System{}); len(notes) != 0 {
		t.Fatalf("nobody: %q", notes)
	}
}
