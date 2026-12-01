package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/paths"
)

// runWindowsRunCLI is `takt worker windows-run [--cores N] [--mem MB]
// [--artifact PATTERN]... -- <command>`: the current directory's git
// checkout (uncommitted changes included) run in a fresh Windows VM from
// this machine's image, the way a job is, without a coordinator. It is for
// trying an image out and for Takt's own end-to-end check.
func runWindowsRunCLI(args []string) int {
	usage := func() int {
		fmt.Fprintln(os.Stderr, "usage: takt worker windows-run [--cores N] [--mem MB] [--artifact PATTERN]... -- <command>")
		return 2
	}
	req := ExecRequest{Cores: 2, MemMB: 4096, Features: []string{"windows"}}
	for len(args) > 0 && args[0] != "--" {
		if len(args) < 2 {
			return usage()
		}
		switch args[0] {
		case "--cores":
			fmt.Sscan(args[1], &req.Cores)
		case "--mem":
			fmt.Sscan(args[1], &req.MemMB)
		case "--artifact":
			req.Artifacts = append(req.Artifacts, args[1])
		default:
			return usage()
		}
		args = args[2:]
	}
	if len(args) < 2 {
		return usage()
	}
	req.Command = joinQuotedWords(args[1:])
	cwd, _ := os.Getwd()
	root, err := exec.Command("git", "-C", cwd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "takt worker windows-run: not in a git repository")
		return 2
	}
	repoRoot := strings.TrimSpace(string(root))
	sha, err := gitship.SnapshotCommit(repoRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "takt worker windows-run:", err)
		return 1
	}
	tmp, err := os.MkdirTemp("", "takt-windows-run-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "takt worker windows-run:", err)
		return 1
	}
	defer os.RemoveAll(tmp)
	req.JobID = "windows-run-" + time.Now().Format("20060102-150405")
	req.RepoID = "windows-run"
	req.SnapshotRef = "refs/takt/windows-run"
	req.RemoteGitURL = filepath.Join(tmp, "repo.git")
	req.WorkDir = cwd
	if rel, err := filepath.Rel(repoRoot, cwd); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		req.WorkSubdir = rel
		// Patterns are typed against the current directory; the VM
		// matches them from the checkout's root.
		for i, p := range req.Artifacts {
			req.Artifacts[i] = path.Join(filepath.ToSlash(rel), filepath.ToSlash(p))
		}
	}
	if branch, baseSHA := gitship.DefaultBranch(repoRoot); branch != "" && !gitship.Shallow(repoRoot) {
		if gitship.PushSnapshot(repoRoot, req.RemoteGitURL, req.SnapshotRef+"-base", baseSHA) == nil {
			req.BaseRef, req.BaseBranch = req.SnapshotRef+"-base", branch
		}
	}
	if err := gitship.PushSnapshot(repoRoot, req.RemoteGitURL, req.SnapshotRef, sha); err != nil {
		fmt.Fprintln(os.Stderr, "takt worker windows-run:", err)
		return 1
	}
	start := time.Now()
	res := RunExec(context.Background(), req, os.Stdout)
	why := ""
	if res.InfraError != "" {
		why = "; " + res.InfraError
	}
	fmt.Fprintf(os.Stderr, "takt: exit %d after %.0fs (VM start and copy %.0fs, command %.0fs)%s\n",
		res.ExitCode, time.Since(start).Seconds(), res.PrepareSec, res.RunSec, why)
	checkout := filepath.Join(paths.CacheDir(), "worktrees", req.RepoID, req.JobID)
	if len(req.Artifacts) > 0 {
		fmt.Fprintf(os.Stderr, "takt: artifacts land in %s\n", checkout)
	} else {
		_ = os.RemoveAll(checkout)
	}
	return res.ExitCode
}

// joinQuotedWords writes argv as takt run's client does: single-quoted
// words for a POSIX shell (one word goes as it is).
func joinQuotedWords(argv []string) string {
	if len(argv) == 1 {
		return argv[0]
	}
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}
