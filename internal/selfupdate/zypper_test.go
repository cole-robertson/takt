package selfupdate

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

var zypperOwner = Owner{Manager: Zypper, Package: "takt", Path: "/usr/bin/takt"}

// zypper's answer to search -s, as --xmlout writes it: the installed
// version and the repository's, with another package whose name only
// contains takt.
const zypperSearch = `<?xml version='1.0'?>
<stream>
<message type="info">Loading repository data...</message>
<search-result version="0.0">
<solvable-list>
<solvable status="installed" name="takt" kind="package" edition="0.1.0-1" arch="x86_64" repository="(System Packages)"/>
<solvable status="not-installed" name="takt" kind="package" edition="0.1.0-1" arch="x86_64" repository="plenty"/>
<solvable status="not-installed" name="takt" kind="package" edition="0.2.0-1" arch="x86_64" repository="plenty"/>
<solvable status="not-installed" name="takt" kind="srcpackage" edition="0.2.0-1" arch="noarch" repository="plenty"/>
</solvable-list>
</search-result>
</stream>
`

// openSUSE's rpm packages are zypper's: an rpm-owned program on a machine
// with zypper and no dnf is zypper's, and with dnf there too, dnf's.
func TestDetectZypper(t *testing.T) {
	path := "/usr/bin/takt"
	owned := map[string]string{"rpm -qf --queryformat %{NAME} " + path: "takt"}
	if got := detect("linux", path, &fakeRunner{has: map[string]bool{"rpm": true, "zypper": true}, answers: owned}); got != (Owner{Zypper, "takt", path}) {
		t.Errorf("openSUSE: %+v", got)
	}
	if got := detect("linux", path, &fakeRunner{has: map[string]bool{"rpm": true, "zypper": true, "dnf": true}, answers: owned}); got.Manager != Dnf {
		t.Errorf("zypper beside dnf: %+v", got)
	}
}

// zypper follows the coordinator's exact version, up or down, as root;
// a worker that runs as the person is told the zypper command.
func TestDecideZypper(t *testing.T) {
	for _, c := range []struct {
		name          string
		current, want string
		offered       []string
		steps         [][]string
	}{
		{"up", "0.1.0", "0.2.0", []string{"0.1.0-1", "0.2.0-1"}, [][]string{{"zypper", "--non-interactive", "install", "--oldpackage", "takt-0.2.0-1"}}},
		{"back with the coordinator", "0.2.0", "0.1.0", []string{"0.1.0-1", "0.2.0-1"}, [][]string{{"zypper", "--non-interactive", "install", "--oldpackage", "takt-0.1.0-1"}}},
	} {
		p := Decide(Facts{Current: c.current, Want: c.want, Owner: zypperOwner, CanRun: true, Asked: true, Offered: c.offered})
		if p.Action != Install || !reflect.DeepEqual(p.Steps, c.steps) {
			t.Errorf("%s: %+v", c.name, p)
		}
	}
	if p := Decide(Facts{Current: "0.1.0", Want: "0.2.0", Owner: zypperOwner, CanRun: true}); p.Action != Query {
		t.Errorf("as root, it asks zypper first: %+v", p)
	}
	p := Decide(Facts{Current: "0.1.0", Want: "0.2.0", Owner: zypperOwner})
	if p.Action != Blocked || p.Fix != "sudo zypper --non-interactive install --oldpackage takt-0.2.0" || !strings.Contains(p.Detail, "can't run zypper") {
		t.Errorf("per user: %+v", p)
	}
	if p := Decide(Facts{Current: "0.1.0", Want: "0.2.0", Owner: zypperOwner, Helper: true}); p.Action != Ask {
		t.Errorf("a whole-machine worker asks its root helper: %+v", p)
	}
	if p := Decide(Facts{Current: "0.1.0", Want: "0.3.0", Owner: zypperOwner, CanRun: true, Asked: true, Offered: []string{"0.2.0-1"}}); p.Action != Blocked || !strings.Contains(p.Detail, "zypper doesn't offer takt 0.3.0") {
		t.Errorf("not offered: %+v", p)
	}
}

// Apply, as root: zypper refreshes Takt's repository alone, finds the
// exact version in its search, and installs it.
func TestApplyAsksZypperForTheExactVersion(t *testing.T) {
	search := "zypper --non-interactive --xmlout search -s --match-exact takt"
	r := &fakeRunner{answers: map[string]string{
		"zypper --non-interactive refresh plenty": "",
		search: zypperSearch,
		"zypper --non-interactive install --oldpackage takt-0.2.0-1": "",
	}}
	res := Apply(context.Background(), zypperOwner, "0.1.0", "0.2.0", r)
	want := []string{"zypper --non-interactive refresh plenty", search, "zypper --non-interactive install --oldpackage takt-0.2.0-1"}
	if !res.OK || !reflect.DeepEqual(r.ran, want) {
		t.Errorf("%+v\nran %q", res, r.ran)
	}

	// Takt's repository under another alias: every repository refreshes.
	r = &fakeRunner{answers: map[string]string{"zypper --non-interactive refresh": "", search: zypperSearch}}
	offered, err := Offered(context.Background(), zypperOwner, r)
	if err != nil || !reflect.DeepEqual(offered, []string{"0.1.0-1", "0.2.0-1"}) || r.ran[1] != "zypper --non-interactive refresh" {
		t.Errorf("offered %q, err %v, ran %q", offered, err, r.ran)
	}
}
