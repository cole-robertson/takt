//go:build linux

package sysinstall

import (
	"testing"

	"takt.now/takt/internal/paths"
)

// The join line's install grants the people their access, then its join
// grants it again for the worker's config: without setfacl, neither says
// so (ensureACL said it once, with the command that installs acl).
func TestNoSetfaclIsSaidOnce(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	sys := paths.System{Account: "takt", Users: []string{"ann"}}
	first, second := GrantPeople(sys), GrantPeople(sys)
	if len(first) != 0 || len(second) != 0 {
		t.Fatalf("GrantPeople repeats the setfacl note: %q, %q", first, second)
	}
}
