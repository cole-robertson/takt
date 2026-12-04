package gitship

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
// only the ref needs setting.
func BundleSnapshot(repoRoot, ref, sha string, haves []string, w io.Writer) (empty bool, err error) {
	if !ValidSnapRef.MatchString(ref) {
		return false, fmt.Errorf("bad snapshot %s %s", ref, sha)
	}
	known, empty, err := BundleBase(repoRoot, sha, haves)
	if err != nil || empty {
		return empty, err
	}
	return false, WriteBundle(repoRoot, ref, sha, known, w)
}

// BundleBase is what a bundle of commit sha leaves out: the haves that
// exist in repoRoot too. empty says the coordinator has every object of sha
// already, so it needs no bundle, only the ref.
func BundleBase(repoRoot, sha string, haves []string) (known []string, empty bool, err error) {
	if !validSHA.MatchString(sha) {
		return nil, false, fmt.Errorf("bad snapshot commit %s", sha)
	}
	known = knownCommits(repoRoot, haves)
	if slices.Contains(known, sha) {
		return known, true, nil
	}
	count, err := outputGitEnv(repoRoot, os.Environ(), append([]string{"rev-list", "--count", sha}, negate(known)...)...)
	if err != nil {
		return nil, false, err
	}
	return known, strings.TrimSpace(count) == "0", nil
}

// bundleMemory keeps git's packing small whatever the repository's size or
// the machine's core count. By default pack-objects searches for deltas on
// a thread per core, each with a window of unbounded size, and maps up to
// gigabytes of packs: on a 24-core machine a 3 GB repository's full bundle
// peaked at 1.4 GB (1.2 GB anonymous) per git, in the agent's session (takt
// run) or the coordinator. With these it peaks at 0.24 GB (0.21 GB anonymous) for
// the same 804 MB bundle, in 52 s instead of 35 s; a bundle of a few new
// commits, the usual one, takes neither noticeably.
var bundleMemory = []string{
	"-c", "pack.threads=1",
	"-c", "pack.windowMemory=64m",
	"-c", "pack.deltaCacheSize=16m",
	"-c", "core.packedGitLimit=128m",
	"-c", "core.packedGitWindowSize=16m",
	"-c", "core.deltaBaseCacheLimit=16m",
}

// WriteBundle streams a bundle of commit sha, named ref, to w as git writes
// it, leaving out what the known commits reach (BundleBase). The bundle
// needs a ref, so ref is set in the caller's repository for as long as the
// bundle takes, then removed. An error can come after part of the bundle
// was written: whoever reads w must then discard what it got.
func WriteBundle(repoRoot, ref, sha string, known []string, w io.Writer) error {
	if !ValidSnapRef.MatchString(ref) || !validSHA.MatchString(sha) {
		return fmt.Errorf("bad snapshot %s %s", ref, sha)
	}
	if err := runGitEnv(repoRoot, os.Environ(), "update-ref", ref, sha); err != nil {
		return err
	}
	defer func() { _ = runGitEnv(repoRoot, os.Environ(), "update-ref", "-d", ref) }()
	return writeBundle(context.Background(), repoRoot, []string{ref}, known, w)
}

// WriteStoreBundle streams a bundle of refs of one of Takt's own stores
// (the coordinator's copy of a repository) to w as git writes it, leaving
// out what the known commits reach, with git's memory bounded as for
// WriteBundle. An error can come after part of the bundle was written.
func WriteStoreBundle(ctx context.Context, store string, refs, known []string, w io.Writer) error {
	for _, r := range refs {
		if !ValidSnapRef.MatchString(r) {
			return fmt.Errorf("bad snapshot ref %s", r)
		}
	}
	return writeBundle(ctx, store, refs, known, w)
}

// CutOff says a bundle's git failed because its reader went away (a broken
// pipe, or its context ended), not of its own accord: the reader's error is
// then the one to report.
func CutOff(err error) bool {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(interface{ Signaled() bool }); ok && ws.Signaled() {
			return true // SIGPIPE, or killed as its context ended
		}
	}
	return errors.Is(err, io.ErrClosedPipe) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "broken pipe")
}

func writeBundle(ctx context.Context, dir string, refs, known []string, w io.Writer) error {
	args := append(append(append(append(ownRepoArgs(dir), bundleMemory...), "bundle", "create", "-q", "-"), refs...), negate(known)...)
	FindGit()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdout = w
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git bundle create: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func negate(commits []string) []string {
	not := make([]string, 0, len(commits))
	for _, c := range commits {
		not = append(not, "^"+c)
	}
	return not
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

// LastUsed is when one of Takt's bare repositories (a coordinator's store,
// a worker's mirror) last took a snapshot or a checkout: every snapshot
// adds a ref, and every checkout of a mirror a worktree.
func LastUsed(bareRepo string) time.Time {
	var last time.Time
	for _, p := range []string{"", "refs/takt", "packed-refs", "FETCH_HEAD", "worktrees", "objects/pack"} {
		if st, err := os.Stat(filepath.Join(bareRepo, p)); err == nil && st.ModTime().After(last) {
			last = st.ModTime()
		}
	}
	return last
}

// RefCommit is the commit ref names in one of Takt's own repositories.
func RefCommit(repo, ref string) (string, error) {
	out, err := outputGitEnv(repo, os.Environ(), "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// SetRef points ref at sha in a bare repository that has the commit already.
func SetRef(bareRepo, ref, sha string) error {
	if !ValidSnapRef.MatchString(ref) || !validSHA.MatchString(sha) {
		return fmt.Errorf("bad snapshot %s %s", ref, sha)
	}
	if err := runGitEnv(bareRepo, os.Environ(), "cat-file", "-e", sha+"^{commit}"); err != nil {
		return fmt.Errorf("%s lacks %s: %w", filepath.Base(bareRepo), sha, err)
	}
	return runGitEnv(bareRepo, os.Environ(), "update-ref", ref, sha)
}

func ensureBare(bareRepo string) error {
	if err := needGit(); err != nil {
		return err
	}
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
