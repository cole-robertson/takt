//go:build linux

package sysinstall

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"takt.now/takt/internal/paths"
)

// SELinux (Fedora, RHEL and its rebuilds, enforcing by default).
//
// systemd starts a service in the domain policy gives its program's label:
// a program labelled bin_t runs unconfined (unconfined_service_t), as any
// program in /usr/local/bin would. Takt's programs live in
// /usr/local/lib/takt, whose label is lib_t, and a service started from a
// lib_t file stays in systemd's own domain, init_t: there the coordinator
// may not make its socket (`listen unix .../coord.sock: bind: permission
// denied`, with nothing in the audit log) and restarted for ever, on a
// fresh install as on one moved in. So the programs' folder is labelled
// bin_t: by a local file-context rule (semanage) where there is semanage,
// which a relabel of the machine keeps, else by chcon. A file the worker
// writes there to update itself takes the folder's label.
//
// Everything else a system install makes or moves in gets the labels
// policy has for where it is (restorecon): a rename keeps a file's label,
// so a per-user install moved in brings its home's (cache_home_t, ...).

// selinuxOn says whether SELinux is enabled here; tests replace it.
var selinuxOn = func() bool {
	if _, err := exec.LookPath("selinuxenabled"); err != nil {
		return false
	}
	return exec.Command("selinuxenabled").Run() == nil
}

// selinuxRun runs an SELinux tool (semanage, restorecon, chcon); tests
// replace it, and say which tools there are with selinuxHas.
var selinuxRun = func(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

var selinuxHas = func(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// programsSpec is the file-context rule for the programs' folder.
func programsSpec(bin string) string { return filepath.Clean(bin) + "(/.*)?" }

// labelSystem labels what the install made or moved in (places) where
// SELinux is on, and the programs' folder bin as programs, so the services
// run unconfined. Nothing in homes (a person's home, a cache left where
// it was) is touched. It returns notes for the person.
func labelSystem(bin string, places []string, homes ...string) (notes []string) {
	if !selinuxOn() {
		return nil
	}
	ruled := false
	if selinuxHas("semanage") {
		spec := programsSpec(bin)
		err := selinuxRun("semanage", "fcontext", "-a", "-t", "bin_t", spec)
		if err != nil { // a rule there already (an earlier install)
			err = selinuxRun("semanage", "fcontext", "-m", "-t", "bin_t", spec)
		}
		if err == nil {
			ruled = true
		} else {
			notes = append(notes, fmt.Sprintf("couldn't add an SELinux file-context rule for %s (%v): labelled it with chcon instead, which a relabel of the whole machine undoes (takt setup again labels it)", bin, err))
		}
	}
	var todo []string
	for _, p := range places {
		if p == "" || inAny(p, homes) {
			continue
		}
		if _, err := os.Lstat(p); err == nil {
			todo = append(todo, p)
		}
	}
	if len(todo) > 0 {
		if err := selinuxRun("restorecon", append([]string{"-R", "-F"}, todo...)...); err != nil {
			notes = append(notes, fmt.Sprintf("couldn't give Takt's folders their SELinux labels (%v): run sudo restorecon -RF %s", err, strings.Join(todo, " ")))
		}
	}
	if !ruled {
		if err := selinuxRun("chcon", "-R", "-t", "bin_t", bin); err != nil {
			notes = append(notes, fmt.Sprintf("couldn't label %s as programs for SELinux (%v): Takt's services can't start until it is (sudo chcon -R -t bin_t %s)", bin, err, bin))
		}
	}
	return notes
}

// unlabelSystem drops the programs' file-context rule on uninstall.
func unlabelSystem(bin string) {
	if selinuxOn() && selinuxHas("semanage") {
		_ = selinuxRun("semanage", "fcontext", "-d", programsSpec(bin))
	}
}

// inAny says whether p is one of dirs or inside one.
func inAny(p string, dirs []string) bool {
	p = filepath.Clean(p)
	for _, d := range dirs {
		if d == "" || d == "/" {
			continue
		}
		d = filepath.Clean(d)
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// relabelPlaces is everything a system install makes or moves in: its
// folders, the marker's folder, the units it writes, sudoers, polkit's
// rule and the command's link.
func relabelPlaces(sys paths.System, units map[string]string) []string {
	places := []string{sys.Home, sys.State, sys.Cache, sys.Bin, filepath.Dir(paths.SystemMarker()), sudoersPath, polkitPath, cliLink}
	for name := range units {
		places = append(places, filepath.Join(unitDir, name))
	}
	sort.Strings(places[8:])
	return places
}
