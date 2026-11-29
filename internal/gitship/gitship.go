package gitship

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/filelock"
)

// RepoRoot returns the git top-level directory for dir.
func RepoRoot(dir string) (string, error) {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("not a git repository: %s", dir)
	}
	return strings.TrimSpace(string(out)), nil
}

// RepoID returns a stable filesystem-safe identifier for a repo root.
func RepoID(repoRoot string) string {
	base := filepath.Base(repoRoot)
	sum := sha256.Sum256([]byte(repoRoot))
	return fmt.Sprintf("%s-%s", base, hex.EncodeToString(sum[:])[:8])
}

// ProjectKey names a project the same in every worktree and clone: the main
// checkout's directory name and its first root commit. Caches and images are
// shared under it; RepoID stays per checkout.
func ProjectKey(repoRoot string) string {
	name := filepath.Base(repoRoot)
	if out, err := exec.Command("git", "-C", repoRoot, "rev-parse", "--path-format=absolute", "--git-common-dir").Output(); err == nil {
		common := filepath.Clean(strings.TrimSpace(string(out)))
		if filepath.Base(common) == ".git" {
			name = filepath.Base(filepath.Dir(common))
		} else {
			name = strings.TrimSuffix(filepath.Base(common), ".git")
		}
	}
	root := ""
	if out, err := exec.Command("git", "-C", repoRoot, "rev-list", "--max-parents=0", "HEAD").Output(); err == nil {
		roots := strings.Fields(string(out))
		if len(roots) > 0 {
			root = roots[len(roots)-1]
		}
	}
	if len(root) >= 8 {
		return name + "-" + root[:8]
	}
	return RepoID(repoRoot)
}

// SnapshotCommit creates a throwaway commit object containing HEAD plus all uncommitted
// tracked changes and untracked non-gitignored files, without touching the local stash,
// index, or working tree.
func SnapshotCommit(repoRoot string) (string, error) {
	headOut, err := exec.Command("git", "-C", repoRoot, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	head := strings.TrimSpace(string(headOut))

	tmpIndex, err := os.CreateTemp("", "takt-index-*")
	if err != nil {
		return "", err
	}
	indexPath := tmpIndex.Name()
	_ = tmpIndex.Close()
	_ = os.Remove(indexPath)
	defer os.Remove(indexPath)

	env := append(os.Environ(), "GIT_INDEX_FILE="+indexPath)

	// Load HEAD into temp index, then stage working tree (tracked + untracked-not-ignored).
	if err := runGitEnv(repoRoot, env, "read-tree", head); err != nil {
		return "", fmt.Errorf("git read-tree: %w", err)
	}
	if err := runGitEnv(repoRoot, env, "add", "-A"); err != nil {
		return "", fmt.Errorf("git add -A: %w", err)
	}
	treeOut, err := outputGitEnv(repoRoot, env, "write-tree")
	if err != nil {
		return "", fmt.Errorf("git write-tree: %w", err)
	}
	tree := strings.TrimSpace(treeOut)

	// If tree matches HEAD's tree, reuse HEAD directly.
	headTreeOut, err := exec.Command("git", "-C", repoRoot, "rev-parse", "HEAD^{tree}").Output()
	if err == nil && strings.TrimSpace(string(headTreeOut)) == tree {
		return head, nil
	}

	commitEnv := append(env,
		"GIT_AUTHOR_NAME=Takt Snapshot",
		"GIT_AUTHOR_EMAIL=takt@localhost",
		"GIT_COMMITTER_NAME=Takt Snapshot",
		"GIT_COMMITTER_EMAIL=takt@localhost",
	)
	commitOut, err := outputGitEnv(repoRoot, commitEnv, "commit-tree", tree, "-p", head, "-m", "takt working-tree snapshot")
	if err != nil {
		return "", fmt.Errorf("git commit-tree: %w", err)
	}
	return strings.TrimSpace(commitOut), nil
}

// PushSnapshot pushes commitSHA to bareRepoPath at refName (creating the bare repo if needed).
// Uses an advisory flock around bare repo creation so parallel `takt run` calls in a fresh
// repo never race on `git init --bare`.
func PushSnapshot(repoRoot, bareRepoPath, refName, commitSHA string) error {
	if err := os.MkdirAll(filepath.Dir(bareRepoPath), 0o755); err != nil {
		return err
	}
	if unlock, err := filelock.Lock(bareRepoPath + ".lock"); err == nil {
		defer unlock()
	}
	if _, err := os.Stat(filepath.Join(bareRepoPath, "HEAD")); os.IsNotExist(err) {
		if err := os.MkdirAll(bareRepoPath, 0o755); err != nil {
			return err
		}
		if err := runGitEnv(bareRepoPath, os.Environ(), "init", "--bare", "-q"); err != nil {
			return fmt.Errorf("init bare repo: %w", err)
		}
	}
	spec := fmt.Sprintf("%s:%s", commitSHA, refName)
	return runGitEnv(repoRoot, os.Environ(), "push", "--no-verify", "--force", "-q", bareRepoPath, spec)
}

// WorkerCacheDir returns the OS cache directory for Takt (~/.cache/takt on Linux,
// ~/Library/Caches/takt on macOS, %LOCALAPPDATA%\takt on Windows).
func WorkerCacheDir() string {
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "takt")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "takt")
}

// WorkerCheckout fetches refName from remoteURL into the worker's cached clone under cacheBase
// and checks out a clean detached worktree for jobID.
// DefaultBranch returns the repository's upstream default branch and its
// commit: origin/HEAD's target, else origin/main, else origin/master. It
// returns "" when there is none.
func DefaultBranch(repoRoot string) (branch, sha string) {
	if out, err := outputGitEnv(repoRoot, os.Environ(), "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		branch = strings.TrimPrefix(strings.TrimSpace(out), "refs/remotes/origin/")
	}
	for _, b := range []string{branch, "main", "master"} {
		if b == "" {
			continue
		}
		if out, err := outputGitEnv(repoRoot, os.Environ(), "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+b+"^{commit}"); err == nil {
			return b, strings.TrimSpace(out)
		}
	}
	return "", ""
}

// SetBase makes refs/remotes/origin/<branch> (and origin/HEAD) in a job's
// checkout point at baseRef's commit, fetching baseRef into the mirror first
// when remoteURL is set, so tools that diff against origin/main work there.
func SetBase(cacheBase, repoID, remoteURL, baseRef, branch, workDir string) error {
	if baseRef == "" || branch == "" {
		return nil
	}
	if cacheBase == "" {
		cacheBase = WorkerCacheDir()
	}
	mirrorDir := filepath.Join(cacheBase, "mirrors", repoID+".git")
	env := append(os.Environ(), "GIT_LFS_SKIP_SMUDGE=1")
	if remoteURL != "" {
		if err := runGitEnv(mirrorDir, env, "fetch", "--force", "-q", remoteURL, baseRef+":"+baseRef); err != nil {
			return fmt.Errorf("fetch %s: %w", baseRef, err)
		}
	}
	sha, err := outputGitEnv(mirrorDir, env, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return fmt.Errorf("resolve %s: %w", baseRef, err)
	}
	ref := "refs/remotes/origin/" + branch
	if err := runGitEnv(workDir, env, "update-ref", ref, strings.TrimSpace(sha)); err != nil {
		return err
	}
	return runGitEnv(workDir, env, "symbolic-ref", "refs/remotes/origin/HEAD", ref)
}

func WorkerCheckout(cacheBase, repoID, remoteURL, refName, jobID string) (string, error) {
	if cacheBase == "" {
		cacheBase = WorkerCacheDir()
	}
	mirrorDir := filepath.Join(cacheBase, "mirrors", repoID+".git")
	if _, err := os.Stat(filepath.Join(mirrorDir, "HEAD")); os.IsNotExist(err) {
		if err := os.MkdirAll(mirrorDir, 0o755); err != nil {
			return "", err
		}
		if err := runGitEnv(mirrorDir, os.Environ(), "init", "--bare", "-q"); err != nil {
			return "", fmt.Errorf("init worker mirror: %w", err)
		}
	}
	fetchEnv := append(os.Environ(), "GIT_LFS_SKIP_SMUDGE=1")
	if remoteURL != "" {
		if err := runGitEnv(mirrorDir, fetchEnv, "fetch", "--force", "-q", remoteURL, refName+":"+refName); err != nil {
			return "", fmt.Errorf("fetch %s: %w", refName, err)
		}
	}

	workDir := filepath.Join(cacheBase, "worktrees", repoID, jobID)
	_ = os.RemoveAll(workDir)
	_ = runGitEnv(mirrorDir, fetchEnv, "worktree", "prune")
	if err := os.MkdirAll(filepath.Dir(workDir), 0o755); err != nil {
		return "", err
	}
	if err := runGitEnv(mirrorDir, fetchEnv,
		"-c", "filter.lfs.process=",
		"-c", "filter.lfs.smudge=",
		"-c", "filter.lfs.clean=",
		"-c", "filter.lfs.required=false",
		"worktree", "add", "--force", "--detach", "-q", workDir, refName,
	); err != nil {
		return "", fmt.Errorf("worktree add: %w", err)
	}
	return workDir, nil
}

// WorkerClone checks refName out for jobID like WorkerCheckout, but as a
// repository of its own that borrows the mirror's objects (alternates), so a
// container can run any git command in it, git lfs install included, without
// touching the mirror. It returns the checkout and the mirror's objects
// directory, which the container needs to see (read-only is enough).
func WorkerClone(cacheBase, repoID, remoteURL, refName, jobID string) (workDir, objectsDir string, err error) {
	if cacheBase == "" {
		cacheBase = WorkerCacheDir()
	}
	mirrorDir := filepath.Join(cacheBase, "mirrors", repoID+".git")
	if _, err := os.Stat(filepath.Join(mirrorDir, "HEAD")); os.IsNotExist(err) {
		if err := os.MkdirAll(mirrorDir, 0o755); err != nil {
			return "", "", err
		}
		if err := runGitEnv(mirrorDir, os.Environ(), "init", "--bare", "-q"); err != nil {
			return "", "", fmt.Errorf("init worker mirror: %w", err)
		}
	}
	env := append(os.Environ(), "GIT_LFS_SKIP_SMUDGE=1")
	if remoteURL != "" {
		if err := runGitEnv(mirrorDir, env, "fetch", "--force", "-q", remoteURL, refName+":"+refName); err != nil {
			return "", "", fmt.Errorf("fetch %s: %w", refName, err)
		}
	}
	sha, err := outputGitEnv(mirrorDir, env, "rev-parse", "--verify", refName+"^{commit}")
	if err != nil {
		return "", "", fmt.Errorf("resolve %s: %w", refName, err)
	}
	sha = strings.TrimSpace(sha)
	objectsDir = filepath.Join(mirrorDir, "objects")
	workDir = filepath.Join(cacheBase, "worktrees", repoID, jobID)
	_ = os.RemoveAll(workDir)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return "", "", err
	}
	if err := runGitEnv(workDir, env, "init", "-q"); err != nil {
		return "", "", fmt.Errorf("init checkout: %w", err)
	}
	alt := filepath.Join(workDir, ".git", "objects", "info", "alternates")
	if err := os.WriteFile(alt, []byte(objectsDir+"\n"), 0o644); err != nil {
		return "", "", err
	}
	if err := runGitEnv(workDir, env,
		"-c", "filter.lfs.process=", "-c", "filter.lfs.smudge=", "-c", "filter.lfs.clean=", "-c", "filter.lfs.required=false",
		"checkout", "-q", "--detach", sha,
	); err != nil {
		return "", "", fmt.Errorf("checkout: %w", err)
	}
	return workDir, objectsDir, nil
}

// WorktreeStatus returns trimmed porcelain git status for workDir.
func WorktreeStatus(workDir string) string {
	out, err := outputGitEnv(workDir, os.Environ(), "status", "--porcelain")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// WorkerCommitResult commits any code changes (tracked + untracked-not-gitignored) made
// during the job and pushes them to resultRef on remoteURL. Returns the result commit SHA
// (empty if the job made no code changes).
func WorkerCommitResult(workDir, remoteURL, resultRef string) (string, error) {
	return WorkerCommitResultSince(workDir, remoteURL, resultRef, "")
}

// WorkerCommitResultSince commits code changes made after baselineStatus (e.g. after [prepare])
// and pushes them to resultRef on remoteURL. If the worktree status is empty or identical to
// baselineStatus, no commit is created and an empty SHA is returned.
func WorkerCommitResultSince(workDir, remoteURL, resultRef, baselineStatus string) (string, error) {
	statusOut, err := outputGitEnv(workDir, os.Environ(), "status", "--porcelain")
	if err != nil {
		return "", err
	}
	cur := strings.TrimSpace(statusOut)
	if cur == "" || cur == strings.TrimSpace(baselineStatus) {
		return "", nil
	}
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=Takt Worker",
		"GIT_AUTHOR_EMAIL=takt@localhost",
		"GIT_COMMITTER_NAME=Takt Worker",
		"GIT_COMMITTER_EMAIL=takt@localhost",
	)
	if err := runGitEnv(workDir, env, "add", "-A"); err != nil {
		return "", err
	}
	if err := runGitEnv(workDir, env, "commit", "--no-verify", "-q", "--no-gpg-sign", "-m", "takt job result"); err != nil {
		return "", err
	}
	shaOut, err := outputGitEnv(workDir, env, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(shaOut)
	if err := runGitEnv(workDir, env, "push", "--no-verify", "--force", "-q", remoteURL, sha+":"+resultRef); err != nil {
		return "", fmt.Errorf("push result commit: %w", err)
	}
	return sha, nil
}

// PullResult fetches resultRef from bareRepoPath and applies its changes to repoRoot.
func PullResult(repoRoot, bareRepoPath, resultRef string) error {
	if err := runGitEnv(repoRoot, os.Environ(), "fetch", "-q", bareRepoPath, resultRef); err != nil {
		return fmt.Errorf("fetch result ref: %w", err)
	}
	// Apply the single result commit's diff cleanly onto the caller's working branch.
	return runGitEnv(repoRoot, os.Environ(), "cherry-pick", "--no-commit", "FETCH_HEAD")
}

// PutBlob stores a file in the content-addressed blob cache and returns its SHA-256 hex.
func PutBlob(blobDir, srcPath string) (string, error) {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(blobDir, hexSum)
	if _, err := os.Stat(dst); os.IsNotExist(err) {
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return "", err
		}
	}
	return hexSum, nil
}

func runGitEnv(dir string, env []string, args ...string) error {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func outputGitEnv(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
