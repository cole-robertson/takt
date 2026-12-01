package gitship

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestLayoutKeepsWhereReposSitRelativeToEachOther(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	cases := []struct {
		name     string
		repo     string
		with     []string
		repoPath string
		places   []string
	}{
		{"none", "/src/app", nil, "", nil},
		{"siblings", "/home/me/src/app", []string{"/home/me/src/lib"}, "app", []string{"lib"}},
		{"two siblings", "/home/me/src/app", []string{"/home/me/src/lib", "/home/me/src/ui"}, "app", []string{"lib", "ui"}},
		{"one level up", "/home/me/src/apps/app", []string{"/home/me/src/libs/lib"}, "apps/app", []string{"libs/lib"}},
		{"deeper library", "/home/me/src/app", []string{"/home/me/src/vendor/lib"}, "app", []string{"vendor/lib"}},
	}
	for _, c := range cases {
		repoPath, places, err := Layout(c.repo, c.with)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if repoPath != c.repoPath || !slices.Equal(places, c.places) {
			t.Errorf("%s: got %q %q, want %q %q", c.name, repoPath, places, c.repoPath, c.places)
		}
		// The relative path between them is the same in the job's root.
		for i, w := range c.with {
			want, _ := filepath.Rel(c.repo, w)
			got, _ := filepath.Rel(filepath.Join("/job", repoPath), filepath.Join("/job", places[i]))
			if got != want {
				t.Errorf("%s: %s is %s from the job's checkout, %s here", c.name, w, got, want)
			}
		}
	}
}

func TestLayoutRefusesWhatItCannotPlace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	cases := []struct {
		name string
		repo string
		with []string
		want string
	}{
		{"itself", "/src/app", []string{"/src/app"}, "is the job's own repository"},
		{"inside the job's repository", "/src/app", []string{"/src/app/vendor/lib"}, "inside the job's own repository"},
		{"holding the job's repository", "/src/mono/app", []string{"/src/mono"}, "is inside --with /src/mono"},
		{"only the root in common", "/home/app", []string{"/opt/lib"}, "share no folder but the filesystem's root"},
		{"two of one name", "/src/app", []string{"/src/a/lib", "/src/b/lib"}, "would both be TAKT_WITH_LIB"},
		{"inside one another", "/src/app", []string{"/src/libs", "/src/libs/lib"}, "inside one another"},
	}
	for _, c := range cases {
		_, _, err := Layout(c.repo, c.with)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
}

func TestValidPlaceStaysInTheJobsRoot(t *testing.T) {
	for _, p := range []string{"lib", "libs/lib", "a.b/c-d"} {
		if !ValidPlace(p) {
			t.Errorf("%q refused", p)
		}
	}
	for _, p := range []string{"", ".", "..", "../lib", "/lib", "a/../../b", "a//b", "a/./b", `a\b`, "lib/"} {
		if ValidPlace(p) {
			t.Errorf("%q allowed", p)
		}
	}
}
