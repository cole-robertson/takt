package gitship

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"takt.now/takt/internal/filelock"
)

// A machine that isn't the coordinator can't push into the coordinator's
// bare repository on disk, so it sends a bundle over HTTPS instead: only the
// objects the coordinator lacks, measured against the refs it already has.

// ValidRepoID and ValidSnapRef keep names that arrive over the network
// inside the coordinator's repos directory and its refs/takt namespace.
var (
	ValidRepoID  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	ValidSnapRef = regexp.MustCompile(`^refs/takt/[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	validSHA     = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Haves lists the commits the newest refs of a bare repository point at,
// newest first, at most n; none when the repository doesn't exist yet.
func Haves(bareRepo string, n int) []string {
	if _, err := os.Stat(filepath.Join(bareRepo, "HEAD")); err != nil {
		return nil
	}
	out, err := outputGitEnv(bareRepo, os.Environ(), "for-each-ref", "--sort=-committerdate", "--count="+strconv.Itoa(n), "--format=%(objectname)", "refs/takt/")
	if err != nil {
		return nil
	}
	var shas []string
	seen := map[string]bool{}
	for _, l := range strings.Fields(out) {
		if validSHA.MatchString(l) && !seen[l] {
			seen[l] = true
			shas = append(shas, l)
		}
	}
	return shas
}

// BundleSnapshot writes a bundle of commit sha, named ref, to w, leaving out
// what haves already reach. It returns empty, writing nothing, when the
// coordinator has every object already (a base branch it got before): then
// only the ref needs setting. The bundle needs a ref, so ref is set in the
// caller's repository for as long as the bundle takes, then removed.
func BundleSnapshot(repoRoot, ref, sha string, haves []string, w io.Writer) (empty bool, err error) {
	if !ValidSnapRef.MatchString(ref) || !validSHA.MatchString(sha) {
		return false, fmt.Errorf("bad snapshot %s %s", ref, sha)
	}
	known := knownCommits(repoRoot, haves)
	if slices.Contains(known, sha) {
		return true, nil
	}
	not := make([]string, 0, len(known))
	for _, h := range known {
		not = append(not, "^"+h)
	}
	count, err := outputGitEnv(repoRoot, os.Environ(), append([]string{"rev-list", "--count", sha}, not...)...)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(count) == "0" {
		return true, nil
	}
	if err := runGitEnv(repoRoot, os.Environ(), "update-ref", ref, sha); err != nil {
		return false, err
	}
	defer func() { _ = runGitEnv(repoRoot, os.Environ(), "update-ref", "-d", ref) }()
	cmd := exec.Command("git", append(append(ownRepoArgs(repoRoot), "bundle", "create", "-q", "-", ref), not...)...)
	cmd.Stdout = w
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("git bundle create: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return false, nil
}

// knownCommits keeps the haves that exist in repoRoot too: git refuses to
// exclude a commit it has never seen.
func knownCommits(repoRoot string, haves []string) []string {
	if len(haves) == 0 {
		return nil
	}
	cmd := exec.Command("git", append(ownRepoArgs(repoRoot), "cat-file", "--batch-check=%(objectname) %(objecttype)")...)
	cmd.Stdin = strings.NewReader(strings.Join(haves, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var known []string
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[1] == "commit" {
			known = append(known, f[0])
		}
	}
	return known
}

// ReceiveBundle fetches the refs/takt refs of a bundle file into a bare
// repository, creating it the first time.
func ReceiveBundle(bareRepo, bundlePath string) error {
	if err := ensureBare(bareRepo); err != nil {
		return err
	}
	return runGitEnv(bareRepo, os.Environ(), "fetch", "-q", "--force", bundlePath, "refs/takt/*:refs/takt/*")
}

// SetRef points ref at sha in a bare repository that has the commit already.
func SetRef(bareRepo, ref, sha string) error {
	if !ValidSnapRef.MatchString(ref) || !validSHA.MatchString(sha) {
		return fmt.Errorf("bad snapshot %s %s", ref, sha)
	}
	if err := runGitEnv(bareRepo, os.Environ(), "cat-file", "-e", sha+"^{commit}"); err != nil {
		return fmt.Errorf("the coordinator doesn't have %s: %w", sha, err)
	}
	return runGitEnv(bareRepo, os.Environ(), "update-ref", ref, sha)
}

func ensureBare(bareRepo string) error {
	if err := os.MkdirAll(filepath.Dir(bareRepo), 0o755); err != nil {
		return err
	}
	if unlock, err := filelock.Lock(bareRepo + ".lock"); err == nil {
		defer unlock()
	}
	if _, err := os.Stat(filepath.Join(bareRepo, "HEAD")); os.IsNotExist(err) {
		if err := os.MkdirAll(bareRepo, 0o755); err != nil {
			return err
		}
		if err := runGitEnv(bareRepo, os.Environ(), "init", "--bare", "-q"); err != nil {
			return fmt.Errorf("init bare repo: %w", err)
		}
	}
	return nil
}
