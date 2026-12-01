//go:build !windows

package worker

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
)

func gitInit(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// withJob ships an app at <base>/apps/app and a library at <base>/lib with
// an uncommitted change into a coordinator's repos folder, as takt run
// --with ../../lib does, and gives the job's request.
func withJob(t *testing.T) (req ExecRequest, remote string) {
	base := t.TempDir()
	app, lib := filepath.Join(base, "apps", "app"), filepath.Join(base, "lib")
	gitInit(t, app, map[string]string{"run.sh": "cat ../../lib/version\n"})
	gitInit(t, lib, map[string]string{"version": "committed\n"})
	if err := os.WriteFile(filepath.Join(lib, "version"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repoPath, places, err := gitship.Layout(app, []string{lib})
	if err != nil {
		t.Fatal(err)
	}
	repos := t.TempDir()
	ref := "refs/takt/snap-1"
	ship := func(dir string) string {
		sha, err := gitship.SnapshotCommit(dir)
		if err != nil {
			t.Fatal(err)
		}
		id := gitship.RepoID(dir)
		if err := gitship.PushSnapshot(dir, filepath.Join(repos, id+".git"), ref, sha); err != nil {
			t.Fatal(err)
		}
		return id
	}
	req = ExecRequest{JobID: "job-1", RepoID: ship(app), SnapshotRef: ref, RepoPath: repoPath,
		With: []model.WithRepo{{Path: places[0], RepoID: ship(lib), SnapshotRef: ref}}}
	return req, filepath.Join(repos, req.RepoID+".git")
}

func TestCheckoutJobPutsWithReposWhereTheySatBesideIt(t *testing.T) {
	for _, clone := range []bool{true, false} {
		req, remote := withJob(t)
		cache := t.TempDir()
		root, repoRoot, objects, err := checkoutJob(cache, req, remote, clone, nil)
		if err != nil {
			t.Fatal(err)
		}
		if root != gitship.JobRoot(cache, req.RepoID, req.JobID) || repoRoot != filepath.Join(root, "apps", "app") {
			t.Fatalf("root %s checkout %s", root, repoRoot)
		}
		if jobRootOf(repoRoot, req) != root {
			t.Fatalf("root of %s is %s", repoRoot, jobRootOf(repoRoot, req))
		}
		// The app's relative path reaches the library's uncommitted change.
		data, err := os.ReadFile(filepath.Join(repoRoot, "..", "..", "lib", "version"))
		if err != nil || string(data) != "uncommitted\n" {
			t.Fatalf("clone=%v: ../../lib/version from the app: %q %v", clone, data, err)
		}
		if clone && len(objects) != 2 {
			t.Fatalf("objects %v", objects)
		}
		env := withEnv(req, root, hostJoin)
		if len(env) != 1 || env[0] != "TAKT_WITH_LIB="+filepath.Join(root, "lib") {
			t.Fatalf("env %v", env)
		}
	}
}

func TestCheckoutJobWithoutWithReposIsTheRoot(t *testing.T) {
	req, remote := withJob(t)
	req.With, req.RepoPath = nil, ""
	cache := t.TempDir()
	root, repoRoot, _, err := checkoutJob(cache, req, remote, true, nil)
	if err != nil || root != repoRoot || jobRootOf(repoRoot, req) != root {
		t.Fatalf("root %s checkout %s: %v", root, repoRoot, err)
	}
	if _, err := os.Stat(filepath.Join(root, "run.sh")); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsVMGetsEachCheckoutInItsPlace(t *testing.T) {
	app, lib := t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(app, "run.cmd"), []byte("type ..\\lib\\version"), 0o644)
	_ = os.WriteFile(filepath.Join(lib, "version"), []byte("1"), 0o644)
	var buf bytes.Buffer
	if err := writeJobTar(&buf, []jobTarPart{{dir: app, prefix: "w/app"}, {dir: lib, prefix: "w/lib"}}, "exit 0\n"); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names[h.Name] = true
	}
	for _, want := range []string{"w/app/run.cmd", "w/lib/version", "takt/job.ps1"} {
		if !names[want] {
			t.Errorf("no %s in %v", want, names)
		}
	}
	s := winJobScript([]string{"TAKT_WITH_LIB=" + winJoin(`C:\w`, "lib")}, []string{"app", "lib"}, "app/crates/cli", "", "cargo build")
	for _, want := range []string{
		"$env:TAKT_WITH_LIB = 'C:\\w\\lib'\n",
		"Set-Location -LiteralPath 'C:\\w\\app'\nif (Test-Path -LiteralPath '.git') { git reset -q }\n",
		"Set-Location -LiteralPath 'C:\\w\\lib'\nif (Test-Path -LiteralPath '.git') { git reset -q }\n",
		"Set-Location -LiteralPath 'C:\\w\\app\\crates\\cli'\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
}

// TAKT_DOCKER_TEST=1: the container sees the job's root, so the app's
// relative path reaches the library, and TAKT_WITH_LIB says where it is.
func TestContainerMountsTheWithRepos(t *testing.T) {
	dockerTest(t)
	req, remote := withJob(t)
	cache := t.TempDir()
	root, repoRoot, objects, err := checkoutJob(cache, req, remote, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.objectsDir, req.withObjects = objects[0], objects[1:]
	req.WorkDir = repoRoot
	req.Command = `sh run.sh && echo "with=$TAKT_WITH_LIB" && git -C "$TAKT_WITH_LIB" status --short`
	req.Container = &model.Container{Image: "alpine/git:latest"}
	var out bytes.Buffer
	res := runInContainer(t.Context(), req, repoRoot, &out)
	if res.ExitCode != 0 || !strings.Contains(out.String(), "uncommitted") || !strings.Contains(out.String(), "with="+filepath.Join(root, "lib")) {
		t.Fatalf("exit %d infra=%q: %s", res.ExitCode, res.InfraError, out.String())
	}
}
