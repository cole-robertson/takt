// Package selfupdate decides how a machine follows its coordinator's build,
// and carries it out.
//
// A worker runs the build its coordinator runs, or a newer release: it only
// moves forwards. How it gets there depends on who put takt on the machine:
//
//   - A package manager (apt, dnf, zypper, pacman, Homebrew) owns the program: the
//     worker asks that package manager for the coordinator's exact version,
//     and never writes over a file the package manager owns. When the
//     package manager doesn't offer that version, or the worker can't run
//     it, the machine says so (Plan.Detail and Plan.Fix) and stays as it is.
//   - Nothing owns it (a tarball on a Mac without Homebrew, the Windows
//     installer, a copy the installer made): the worker replaces itself,
//     following Fastframe's rules (fastframe-update): a release's build is
//     checked against the release's signed checksums.txt, and a machine on a
//     stable release never moves to a pre-release on its own.
package selfupdate

import (
	"regexp"
	"strconv"
	"strings"
)

// releaseVersion matches the versions a release has: 0.2.0, 0.2.0-rc.1;
// never a development build (0.1.0-dev, 0.1.0+37a220a).
var releaseVersion = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)

// NewestHeader names, in a coordinator's answer to its own machine's worker,
// the newest release its fleet runs when that is newer than the coordinator.
const NewestHeader = "X-Takt-Newest-Release"

// Wanted is the version a machine moves to: the coordinator's, or newest,
// what the coordinator told its own machine's worker (NewestHeader), when
// that worker can have root install a package (helper). The package restarts
// the coordinator on the new build with it. Any other install would update
// the worker alone.
func Wanted(coordinator, newest string, helper bool) string {
	if helper && Compare(newest, coordinator) > 0 {
		return newest
	}
	return coordinator
}

// IsRelease says whether v is a published release's version, which has a
// GitHub release with signed checksums and, if stable, packages.
func IsRelease(v string) bool {
	return releaseVersion.MatchString(v) && !strings.HasSuffix(v, "-dev")
}

// IsPrerelease says whether v is a release's pre-release (0.2.0-rc.1).
func IsPrerelease(v string) bool {
	return IsRelease(v) && strings.Contains(v, "-")
}

// IsDevelopment says whether v is a development build that never updates
// itself (a build without a version, or go run's).
func IsDevelopment(v string) bool {
	return v == "" || strings.HasPrefix(v, "dev")
}

// PackageVersion is v as the DEB and RPM packages spell it: a pre-release's
// "-" becomes "~", which sorts before the release (0.2.0~rc.1 < 0.2.0).
func PackageVersion(v string) string {
	return strings.Replace(v, "-", "~", 1)
}

// archPrerelease matches a pre-release as an Arch package spells it: a
// pkgver can't hold a "-", so 0.2.0-rc.1 is 0.2.0rc.1 there.
var archPrerelease = regexp.MustCompile(`^(\d+\.\d+\.\d+)((?:alpha|beta|rc)\.\d+)$`)

// Upstream is the Takt version a package manager's version names: without
// an epoch ("1:"), without the package's own revision ("-1"), and with a
// pre-release's "~" (DEB, RPM) or missing "-" (Arch) a "-" again. Takt's
// own version never has a "-" in a package's spelling (PackageVersion), so
// the last one starts the revision.
func Upstream(pkgVersion string) string {
	v := strings.TrimSpace(pkgVersion)
	if i := strings.Index(v, ":"); i >= 0 {
		if _, err := strconv.Atoi(v[:i]); err == nil {
			v = v[i+1:]
		}
	}
	if i := strings.LastIndex(v, "-"); i >= 0 {
		v = v[:i]
	}
	if m := archPrerelease.FindStringSubmatch(v); m != nil {
		return m[1] + "-" + m[2]
	}
	return strings.Replace(v, "~", "-", 1)
}

// Compare orders two release versions by semantic-version precedence: -1,
// 0 or 1. A pre-release sorts before its release; versions that aren't
// releases compare as equal.
func Compare(a, b string) int {
	pa, oka := parseSemver(a)
	pb, okb := parseSemver(b)
	if !oka || !okb {
		return 0
	}
	for i := range 3 {
		if pa.core[i] != pb.core[i] {
			return sign(pa.core[i] - pb.core[i])
		}
	}
	switch {
	case pa.pre == "" && pb.pre == "":
		return 0
	case pa.pre == "":
		return 1
	case pb.pre == "":
		return -1
	}
	as, bs := strings.Split(pa.pre, "."), strings.Split(pb.pre, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		an, aerr := strconv.Atoi(as[i])
		bn, berr := strconv.Atoi(bs[i])
		switch {
		case aerr == nil && berr == nil:
			if an != bn {
				return sign(an - bn)
			}
		case aerr == nil:
			return -1 // numeric identifiers sort first
		case berr == nil:
			return 1
		case as[i] != bs[i]:
			if as[i] < bs[i] {
				return -1
			}
			return 1
		}
	}
	return sign(len(as) - len(bs))
}

type semver struct {
	core [3]int
	pre  string
}

func parseSemver(v string) (semver, bool) {
	if !IsRelease(v) {
		return semver{}, false
	}
	var s semver
	core, pre, _ := strings.Cut(v, "-")
	s.pre = pre
	for i, p := range strings.Split(core, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return semver{}, false
		}
		s.core[i] = n
	}
	return s, true
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
