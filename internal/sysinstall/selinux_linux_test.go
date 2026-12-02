//go:build linux

package sysinstall

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
)

// fakeSELinux records the SELinux tools run, with the tools there are and
// those that fail.
func fakeSELinux(t *testing.T, on bool, have []string, failing ...string) *[]string {
	t.Helper()
	oldOn, oldRun, oldHas := selinuxOn, selinuxRun, selinuxHas
	t.Cleanup(func() { selinuxOn, selinuxRun, selinuxHas = oldOn, oldRun, oldHas })
	var ran []string
	selinuxOn = func() bool { return on }
	selinuxHas = func(name string) bool { return slices.Contains(have, name) }
	selinuxRun = func(name string, args ...string) error {
		line := strings.Join(append([]string{name}, args...), " ")
		ran = append(ran, line)
		for _, f := range failing {
			if strings.HasPrefix(line, f) {
				return errors.New("refused")
			}
		}
		return nil
	}
	return &ran
}

func tree(t *testing.T) (root, state, bin, home string) {
	t.Helper()
	root = t.TempDir()
	state = filepath.Join(root, "var/lib/takt/state")
	bin = filepath.Join(root, "usr/local/lib/takt")
	home = filepath.Join(root, "home/ann")
	for _, d := range []string{state, bin, filepath.Join(home, ".cache/takt")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root, state, bin, home
}

// The programs' folder is labelled as programs (bin_t), by a file-context
// rule where there is semanage: systemd runs a service from a lib_t file
// in its own domain (init_t), where the coordinator can't bind its
// socket. The rest gets its place's labels; a home, and what isn't there,
// are left alone.
func TestLabelSystemWithSemanage(t *testing.T) {
	root, state, bin, home := tree(t)
	ran := fakeSELinux(t, true, []string{"semanage"})
	places := []string{filepath.Dir(state), state, filepath.Join(home, ".cache/takt"), bin, filepath.Join(root, "etc/takt")}
	if notes := labelSystem(bin, places, home); notes != nil {
		t.Fatalf("notes %q", notes)
	}
	want := []string{
		"semanage fcontext -a -t bin_t " + bin + "(/.*)?",
		"restorecon -R -F " + filepath.Dir(state) + " " + state + " " + bin,
	}
	if !slices.Equal(*ran, want) {
		t.Fatalf("ran %q", *ran)
	}
}

// A rule there already is modified; no semanage (or one that refuses)
// means chcon, after restorecon, and a note on what undoes it.
func TestLabelSystemWithoutARule(t *testing.T) {
	_, state, bin, _ := tree(t)
	ran := fakeSELinux(t, true, []string{"semanage"}, "semanage fcontext -a")
	if notes := labelSystem(bin, []string{state, bin}); notes != nil || !slices.Contains(*ran, "semanage fcontext -m -t bin_t "+bin+"(/.*)?") || slices.ContainsFunc(*ran, func(l string) bool { return strings.HasPrefix(l, "chcon") }) {
		t.Fatalf("existing rule: %q %q", notes, *ran)
	}

	ran = fakeSELinux(t, true, nil)
	if notes := labelSystem(bin, []string{state, bin}); notes != nil || !slices.Equal(*ran, []string{"restorecon -R -F " + state + " " + bin, "chcon -R -t bin_t " + bin}) {
		t.Fatalf("no semanage: %q %q", notes, *ran)
	}

	ran = fakeSELinux(t, true, []string{"semanage"}, "semanage")
	notes := labelSystem(bin, []string{state, bin})
	if len(notes) != 1 || !strings.Contains(notes[0], "relabel of the whole machine undoes") || (*ran)[len(*ran)-1] != "chcon -R -t bin_t "+bin {
		t.Fatalf("semanage refused: %q %q", notes, *ran)
	}

	ran = fakeSELinux(t, true, nil, "chcon", "restorecon")
	notes = labelSystem(bin, []string{state, bin})
	if len(notes) != 2 || !strings.Contains(notes[1], "sudo chcon -R -t bin_t "+bin) {
		t.Fatalf("all refused: %q %q", notes, *ran)
	}
}

func TestLabelSystemWithSELinuxOff(t *testing.T) {
	_, state, bin, _ := tree(t)
	ran := fakeSELinux(t, false, []string{"semanage"})
	labelSystem(bin, []string{state, bin})
	unlabelSystem(bin)
	if len(*ran) != 0 {
		t.Fatalf("ran %q", *ran)
	}
	ran = fakeSELinux(t, true, []string{"semanage"})
	unlabelSystem(bin)
	if !slices.Equal(*ran, []string{"semanage fcontext -d " + bin + "(/.*)?"}) {
		t.Fatalf("uninstall ran %q", *ran)
	}
}

func TestRelabelPlacesCoverTheInstall(t *testing.T) {
	sys := paths.SystemLayout("linux")
	got := relabelPlaces(sys, map[string]string{"takt.slice": "", "takt-worker.service": "", "takt.service": ""})
	for _, want := range []string{"/var/lib/takt", "/var/lib/takt/state", "/var/cache/takt", "/usr/local/lib/takt",
		filepath.Dir(paths.SystemMarker()), "/etc/sudoers.d/takt", "/etc/polkit-1/rules.d/50-takt.rules", "/usr/local/bin/takt",
		"/etc/systemd/system/takt.service", "/etc/systemd/system/takt-worker.service", "/etc/systemd/system/takt.slice"} {
		if !slices.Contains(got, want) {
			t.Fatalf("%q lacks %s", got, want)
		}
	}
}
