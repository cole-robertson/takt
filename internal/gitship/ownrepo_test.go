package gitship

import (
	"slices"
	"testing"
)

// Takt's own repositories are safe whoever owns their files: a cache moved
// into the system install can keep the person as owner, and git refuses
// such a repository ("dubious ownership") unless told it is safe. -c on
// the command line is protected configuration, which git honours for it.
func TestOwnRepoArgsTrustTheRepository(t *testing.T) {
	got := ownRepoArgs("/cache/mirrors/x.git")
	if !slices.Equal(got, []string{"-c", "safe.directory=*", "-C", "/cache/mirrors/x.git"}) {
		t.Fatalf("%q", got)
	}
}
