//go:build !windows

package worker

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

// In a Windows machine's WSL distro the job is checked out on the
// distro's disk from the Windows mirror (seen through /mnt/c), runs in its
// subfolder, its artifacts go back to the Windows checkout folder, and the
// distro keeps no checkout.
func TestVMJobChecksOutFromTheHostsMirrorAndCopiesArtifactsBack(t *testing.T) {
	t.Setenv("TAKT_CACHE_DIR", t.TempDir())
	src := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(src, "init", "-q")
	_ = os.MkdirAll(filepath.Join(src, "app"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "app", "main.txt"), []byte("hi"), 0o644)
	git(src, "add", ".")
	git(src, "commit", "-qm", "one")
	sha := git(src, "rev-parse", "HEAD")
	mirror := filepath.Join(t.TempDir(), "repo.git")
	git(src, "init", "-q", "--bare", mirror)
	git(src, "push", "-q", mirror, sha+":refs/takt/snap-1")

	artifacts := t.TempDir()
	var ranIn, root string
	old := runInContainerFn
	runInContainerFn = func(_ context.Context, req ExecRequest, repoRoot string, _ io.Writer) ExecResult {
		ranIn, root = req.WorkDir, repoRoot
		if b, err := os.ReadFile(filepath.Join(req.WorkDir, "main.txt")); err != nil || string(b) != "hi" {
			t.Errorf("checkout: %q %v", b, err)
		}
		_ = os.WriteFile(filepath.Join(repoRoot, "app", "out.txt"), []byte("built"), 0o644)
		return ExecResult{ExitCode: 0}
	}
	defer func() { runInContainerFn = old }()
	var log bytes.Buffer
	res := runVMJob(context.Background(), vmJobRequest{
		Request:     ExecRequest{JobID: "j1", RepoID: "r1", SnapshotRef: "refs/takt/snap-1", WorkSubdir: "app", Artifacts: []string{"app/*.txt"}, Container: &model.Container{}},
		Mirror:      mirror,
		ArtifactsTo: artifacts,
	}, &log)
	if res.ExitCode != 0 || res.InfraError != "" {
		t.Fatalf("%+v %s", res, log.String())
	}
	if ranIn != filepath.Join(root, "app") {
		t.Errorf("ran in %q, checkout %q", ranIn, root)
	}
	if b, _ := os.ReadFile(filepath.Join(artifacts, "app", "out.txt")); string(b) != "built" {
		t.Errorf("artifact %q; log %s", b, log.String())
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("the checkout stayed: %v", err)
	}
	// A snapshot the mirror lacks fails as Takt's problem, not the job's.
	res = runVMJob(context.Background(), vmJobRequest{Request: ExecRequest{JobID: "j2", RepoID: "r1", SnapshotRef: "refs/takt/none"}, Mirror: mirror}, &log)
	if res.ExitCode == 0 || !strings.HasPrefix(res.InfraError, "git checkout in the Linux VM: ") {
		t.Errorf("%+v", res)
	}
}

func TestProvisionScriptMountsTheCacheAtTheMacsPath(t *testing.T) {
	s := provisionScript("/Users/dev/Library/Caches/takt", "192.168.50.136 workstation.local # takt", "0.1.0+x")
	for _, want := range []string{
		"mount -t virtiofs com.apple.virtio-fs.automount /mnt/takt-share",
		"sudo mkdir -p '/Users/dev/Library/Caches'",
		"sudo ln -sfn '/mnt/takt-share/takt' '/Users/dev/Library/Caches/takt'",
		"'192.168.50.136 workstation.local # takt'",
		"docker.io",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

func TestMarkerFilterKeepsTheResultLineOutOfTheLog(t *testing.T) {
	var log bytes.Buffer
	f := &markerFilter{w: &log}
	_, _ = f.Write([]byte("warning: slow\n"))
	_, _ = f.Write([]byte("\n__TAKT_RESULT__{\"exit_code\":0}\n"))
	if log.String() != "warning: slow\n\n" {
		t.Fatalf("log %q", log.String())
	}
}

func TestAMarkerOfAJobThatIsGoneDoesNotKeepTheVMUp(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "old")
	_ = os.WriteFile(stale, nil, 0o644) // written before markers named a process
	if markerAlive(stale) {
		t.Fatal("an empty marker kept the VM up")
	}
	gone := filepath.Join(dir, "gone")
	_ = os.WriteFile(gone, []byte("999999999"), 0o644)
	if markerAlive(gone) {
		t.Fatal("a marker of a dead process kept the VM up")
	}
	live := filepath.Join(dir, "live")
	_ = os.WriteFile(live, []byte(strconv.Itoa(os.Getpid())), 0o644)
	if !markerAlive(live) {
		t.Fatal("a running job's marker was ignored")
	}
}
