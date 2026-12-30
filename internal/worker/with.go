package worker

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/gitship"
)

// A job that builds against other repositories (takt run --with) has a job
// root holding its own checkout at req.RepoPath and each of them at its
// Path, as they sit on the submitting machine (gitship.Layout), so relative
// paths between them resolve in the job. Without them the root is the
// checkout itself, as it always was. Artifacts are collected from the root
// either way: the coordinator puts RepoPath in front of their patterns.

// checkoutJob checks the job's snapshot out under its root, and each
// repository it builds against beside it, from the mirrors of cacheBase
// ("" for this machine's). remote is where the job's own snapshot is
// fetched from ("" when its mirror has it); the others come from beside it.
// clone makes each a repository of its own that borrows its mirror's
// objects (gitship.WorkerCloneAt) instead of a worktree of the mirror; then
// objects are those mirrors' objects directories, the job's own first. It
// sets origin/<base> in the job's own checkout.
func checkoutJob(cacheBase string, req ExecRequest, remote string, clone bool, out io.Writer) (root, repoRoot string, objects []string, err error) {
	root = gitship.JobRoot(cacheBase, req.RepoID, req.JobID)
	repoRoot = jobRepoRoot(root, req)
	checkout := func(repoID, remote, ref, dir string) error {
		if !clone {
			return gitship.WorkerCheckoutAt(cacheBase, repoID, remote, ref, dir)
		}
		obj, err := gitship.WorkerCloneAt(cacheBase, repoID, remote, ref, dir)
		if err == nil {
			objects = append(objects, obj)
		}
		return err
	}
	if repoRoot != root {
		_ = os.RemoveAll(root) // an earlier attempt's
	}
	if err := checkout(req.RepoID, remote, req.SnapshotRef, repoRoot); err != nil {
		return "", "", nil, err
	}
	if err := gitship.SetBase(cacheBase, req.RepoID, remote, req.BaseRef, req.BaseBranch, repoRoot); err != nil && out != nil {
		fmt.Fprintf(out, "takt: no origin/%s in this checkout: %v\n", req.BaseBranch, err)
	}
	for _, w := range req.With {
		if !gitship.ValidPlace(w.Path) || !emptyPlace(root, w.Path) {
			return "", "", nil, fmt.Errorf("bad place %q for --with %s", w.Path, w.RepoID)
		}
		wremote := ""
		if remote != "" {
			wremote = filepath.Join(filepath.Dir(remote), w.RepoID+".git")
		}
		if err := checkout(w.RepoID, wremote, w.SnapshotRef, filepath.Join(root, filepath.FromSlash(w.Path))); err != nil {
			return "", "", nil, fmt.Errorf("--with %s: %w", w.Path, err)
		}
	}
	if len(req.With) > 0 && out != nil {
		var names []string
		subs := 0
		for _, w := range req.With {
			if w.Submodule {
				subs++
			} else {
				names = append(names, w.Path)
			}
		}
		if len(names) > 0 {
			fmt.Fprintf(out, "takt: building against %s, beside %s\n", strings.Join(names, ", "), req.RepoPath)
		}
		if subs > 0 {
			fmt.Fprintf(out, "takt: with %d submodules as they are on the submitting machine\n", subs)
		}
	}
	return root, repoRoot, objects, nil
}

// jobRepoRoot is where the job's own checkout is under root.
func jobRepoRoot(root string, req ExecRequest) string {
	if len(req.With) == 0 || !gitship.ValidPlace(req.RepoPath) {
		return root
	}
	return filepath.Join(root, filepath.FromSlash(req.RepoPath))
}

// jobRootOf is the job's root, given its own checkout: the folder that
// holds it and the repositories it builds against.
func jobRootOf(repoRoot string, req ExecRequest) string {
	if len(req.With) == 0 || !gitship.ValidPlace(req.RepoPath) {
		return repoRoot
	}
	root := repoRoot
	for range strings.Split(req.RepoPath, "/") {
		root = filepath.Dir(root)
	}
	return root
}

// jobRepos are the repositories checked out under the job's root: its own
// and each it builds against.
func jobRepos(root string, req ExecRequest) []string {
	repos := []string{jobRepoRoot(root, req)}
	for _, w := range req.With {
		repos = append(repos, filepath.Join(root, filepath.FromSlash(w.Path)))
	}
	return repos
}

// withEnv are the job's TAKT_WITH_<NAME>=<where it is> variables: root is
// the job's root as the job sees it, and join puts a slash-separated place
// under it the way the job's system writes paths.
func withEnv(req ExecRequest, root string, join func(root, p string) string) []string {
	var env []string
	for _, w := range req.With {
		if !w.Submodule {
			env = append(env, w.Name()+"="+join(root, w.Path))
		}
	}
	return env
}

// hostJoin writes a place under root as this machine does.
func hostJoin(root, p string) string { return filepath.Join(root, filepath.FromSlash(p)) }

// slashJoin writes a place under root with slashes (a macOS VM's share).
func slashJoin(root, p string) string { return path.Join(root, p) }

// winJoin writes a place under root with backslashes (a Windows VM).
func winJoin(root, p string) string {
	if p == "" {
		return root
	}
	return strings.TrimRight(root, `\`) + `\` + strings.ReplaceAll(p, "/", `\`)
}

// A checkout can contain symlinks. Never let a secondary checkout follow
// one, or clear a directory that already contains files from the parent.
func emptyPlace(root, place string) bool {
	dir := root
	for _, part := range strings.Split(place, "/") {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return true
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) == 0
}
