package coord

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/container"
	"takt.now/takt/internal/gitship"

	"takt.now/takt/internal/model"
)

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "commit", "-qm", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func TestShipProjectPicksContainerMacVMOrHere(t *testing.T) {
	state := t.TempDir()
	cases := []struct {
		name      string
		files     map[string]string
		features  []string
		container bool
		here      bool
	}{
		{"root Dockerfile", map[string]string{"Dockerfile": "FROM alpine\n"}, nil, true, false},
		{"no image runs here", map[string]string{"README": "x"}, nil, false, true},
		{"darwin runs in a macOS VM", map[string]string{"Dockerfile": "FROM alpine\n"}, []string{"darwin"}, false, false},
		{"darwin without an image still ships", map[string]string{"README": "x"}, []string{"xcode"}, false, false},
		{"prepare runs in the image", map[string]string{"Dockerfile": "FROM alpine\n", "takt.yml": "prepare: bundle install\n"}, nil, true, false},
		{"takt.yml's Dockerfile wins", map[string]string{"ci.Dockerfile": "FROM alpine\n", "takt.yml": "image: ci.Dockerfile\n"}, nil, true, false},
		{"devcontainer wins", map[string]string{".devcontainer/devcontainer.json": `{"image": "alpine"}`, "takt.yml": "prepare: x\n"}, nil, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := gitRepo(t, tc.files)
			j := model.Job{Command: "cargo test", WorkDir: dir, Needs: model.Needs{Features: tc.features}}
			if _, err := ShipProject(context.Background(), NewClient(state), nil, &j); err != nil {
				t.Fatal(err)
			}
			if j.Here != tc.here {
				t.Fatalf("here=%v want %v", j.Here, tc.here)
			}
			if got := j.SnapshotRef != ""; got == tc.here {
				t.Fatalf("shipped=%v for here=%v", got, tc.here)
			}
			if got := j.Container != nil; got != tc.container {
				t.Fatalf("container=%v want %v (%+v)", got, tc.container, j.Container)
			}
		})
	}
}

func TestShipProjectOutsideGitRunsHere(t *testing.T) {
	j := model.Job{Command: "true", WorkDir: t.TempDir()}
	if _, err := ShipProject(context.Background(), NewClient(t.TempDir()), nil, &j); err != nil {
		t.Fatal(err)
	}
	if !j.Here || j.SnapshotRef != "" {
		t.Fatalf("here=%v snapshot=%q", j.Here, j.SnapshotRef)
	}
	if j.NoImage {
		t.Error("a checkout outside git isn't one without an image")
	}
}

// takt run -- echo hello from the home folder, the first job the installer
// suggests, was told to git init the home folder and add a .devcontainer
// to it. It runs here with one line that says how to use the other
// machines, with or without git.
func TestAJobFromTheHomeFolderGetsNoProjectAdvice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, path := range []string{os.Getenv("PATH"), t.TempDir()} {
		t.Setenv("PATH", path)
		for _, dir := range []string{home, filepath.Dir(home)} {
			ctx, notes := WithNotes(context.Background())
			j := model.Job{Command: "echo hello", WorkDir: dir}
			if _, err := ShipProject(ctx, NewClient(t.TempDir()), nil, &j); err != nil {
				t.Fatal(err)
			}
			text := strings.Join(notes.Lines(), "\n")
			if !j.Here || len(notes.Lines()) != 1 || strings.Contains(text, "git init") || strings.Contains(text, "devcontainer") || !strings.Contains(text, "isn't in a project, so this job runs here") || !strings.Contains(text, "Run takt inside a project") {
				t.Fatalf("%s: here=%v notes %q", dir, j.Here, text)
			}
		}
	}
	// A folder in it is a project to be: the advice stays.
	ctx, notes := WithNotes(context.Background())
	j := model.Job{Command: "true", WorkDir: t.TempDir()}
	if _, err := ShipProject(ctx, NewClient(t.TempDir()), nil, &j); err != nil {
		t.Fatal(err)
	}
	if text := strings.Join(notes.Lines(), "\n"); strings.Contains(text, "Run takt inside a project") {
		t.Fatalf("a project folder: %q", text)
	}
}

// The installer's first job, from the home folder, showed on the dashboard
// as "newuser · newuser": the home folder's name as its project. A folder
// in no project names none; a folder in it still names itself.
func TestProjectOfAHomeFolderIsNone(t *testing.T) {
	home := filepath.Join(t.TempDir(), "newuser")
	if err := os.MkdirAll(filepath.Join(home, "webapp"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for dir, want := range map[string]string{home: "", filepath.Dir(home): "", filepath.Join(home, "webapp"): "webapp", "": ""} {
		if got := ProjectOf(dir); got != want {
			t.Errorf("ProjectOf(%q) = %q, want %q", dir, got, want)
		}
	}
}

// On a machine without git, "Run git init there" can't work: the note says
// git is missing and how to install it.
func TestShipProjectSaysGitIsMissing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	ctx, notes := WithNotes(context.Background())
	j := model.Job{Command: "true", WorkDir: dir}
	if _, err := ShipProject(ctx, NewClient(t.TempDir()), nil, &j); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(notes.Lines(), "\n")
	if !j.Here || !strings.Contains(text, "git isn't installed on this machine") || !strings.Contains(text, "install") || strings.Contains(text, "Run git init there") {
		t.Fatalf("here=%v note %q", j.Here, text)
	}
	j = model.Job{Command: "cmd /c ver", WorkDir: dir, Needs: model.Needs{Features: []string{"windows"}}}
	if _, err := ShipProject(ctx, NewClient(t.TempDir()), nil, &j); err == nil || !strings.Contains(err.Error(), "git isn't installed on this machine") {
		t.Fatalf("a Windows job: %v", err)
	}
}

// A job Takt makes --here because its project has no image tells the agent
// what that costs and to create a .devcontainer, and the dashboard learns why.
func TestShipProjectNoImageTellsAgentToCreateOne(t *testing.T) {
	dir := gitRepo(t, map[string]string{"README": "x"})
	ctx, notes := WithNotes(context.Background())
	j := model.Job{Command: "go test ./...", WorkDir: dir}
	if _, err := ShipProject(ctx, NewClient(t.TempDir()), nil, &j); err != nil {
		t.Fatal(err)
	}
	if !j.Here || !j.NoImage {
		t.Fatalf("here=%v no_image=%v", j.Here, j.NoImage)
	}
	text := strings.Join(notes.Lines(), "\n")
	for _, want := range []string{filepath.Base(dir) + " has no image", "only on " + thisMachine(), "your other machines can't help", container.AddImage} {
		if !strings.Contains(text, want) {
			t.Errorf("note lacks %q: %q", want, text)
		}
	}
}

// A Windows job ships its checkout for a Windows VM: never into the
// project's Linux image, without the project's POSIX prepare step, and
// never --here on whatever machine submitted it.
func TestShipProjectSendsWindowsJobsToAVM(t *testing.T) {
	dir := gitRepo(t, map[string]string{"Dockerfile": "FROM alpine\n", "takt.yml": "prepare: bundle install\n"})
	j := model.Job{Command: "cmd /c ver", WorkDir: dir, Needs: model.Needs{Features: []string{"windows"}}}
	if _, err := ShipProject(context.Background(), NewClient(t.TempDir()), nil, &j); err != nil {
		t.Fatal(err)
	}
	if j.Container != nil || j.Here || j.SnapshotRef == "" || j.PrepareCmd != "" {
		t.Fatalf("container=%v here=%v snapshot=%q prepare=%q", j.Container != nil, j.Here, j.SnapshotRef, j.PrepareCmd)
	}
	plain := model.Job{Command: "cmd /c ver", WorkDir: t.TempDir(), Needs: model.Needs{Features: []string{"windows"}}}
	if _, err := ShipProject(context.Background(), NewClient(t.TempDir()), nil, &plain); err == nil || plain.Here || !strings.Contains(err.Error(), "git init") {
		t.Fatalf("outside git: here=%v err=%v", plain.Here, err)
	}
}

func TestPrepareGoesIntoTheImageJob(t *testing.T) {
	dir := gitRepo(t, map[string]string{"Dockerfile": "FROM alpine\n", "takt.yml": "prepare: bundle install\n"})
	j := model.Job{Command: "bundle exec rspec", WorkDir: dir}
	if _, err := ShipProject(context.Background(), NewClient(t.TempDir()), nil, &j); err != nil {
		t.Fatal(err)
	}
	if j.Container == nil || j.PrepareCmd != "bundle install" {
		t.Fatalf("container=%v prepare=%q", j.Container != nil, j.PrepareCmd)
	}
	// It names the build the worker tags, so the registry keeps it meanwhile.
	if want := container.ImageHash(dir, j.Container); j.Container.ImageHash == "" || j.Container.ImageHash != want {
		t.Fatalf("image hash %q, want %q", j.Container.ImageHash, want)
	}
}

// A takt.yml job gets the project's secrets and its own; any other job only
// the project's. The image takt.yml names is the one the job runs in.
func TestShipProjectReadsTaktYML(t *testing.T) {
	t.Setenv("TAKT_TEST_SHARED", "s")
	t.Setenv("TAKT_TEST_OWN", "o")
	yml := "image: ci.Dockerfile\nprepare: bin/setup\nsecrets: [TAKT_TEST_SHARED]\njobs:\n  test:\n    run: go test ./...\n    secrets: { OWN: $TAKT_TEST_OWN }\n"
	dir := gitRepo(t, map[string]string{"ci.Dockerfile": "FROM alpine\n", "takt.yml": yml})
	for named, want := range map[string]string{"test": "OWN,TAKT_TEST_SHARED", "": "TAKT_TEST_SHARED"} {
		j := model.Job{Command: "go test ./...", WorkDir: dir, NamedJob: named}
		if _, err := ShipProject(context.Background(), NewClient(t.TempDir()), nil, &j); err != nil {
			t.Fatal(err)
		}
		if j.Container == nil || j.Container.Dockerfile != "ci.Dockerfile" || j.PrepareCmd != "bin/setup" {
			t.Fatalf("%q: container %+v prepare %q", named, j.Container, j.PrepareCmd)
		}
		if got := strings.Join(j.SecretNames, ","); got != want {
			t.Fatalf("%q: secrets %s, want %s", named, got, want)
		}
	}
}

func TestTheDefaultBranchShipsWithTheSnapshot(t *testing.T) {
	dir := gitRepo(t, map[string]string{"Dockerfile": "FROM alpine\n"})
	git := func(d string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin := filepath.Join(t.TempDir(), "origin.git")
	git(dir, "init", "-q", "--bare", origin)
	git(dir, "branch", "-M", "main")
	git(dir, "remote", "add", "origin", origin)
	git(dir, "push", "-q", "origin", "main")
	git(dir, "fetch", "-q", "origin")
	git(dir, "remote", "set-head", "origin", "main")
	mainSHA := git(dir, "rev-parse", "origin/main")
	_ = os.WriteFile(filepath.Join(dir, "work.txt"), []byte("uncommitted"), 0o644)

	state := t.TempDir()
	j := model.Job{ID: "j1", Command: "true", WorkDir: dir}
	if _, err := ShipProject(context.Background(), NewClient(state), nil, &j); err != nil {
		t.Fatal(err)
	}
	if j.BaseBranch != "main" || j.BaseRef == "" {
		t.Fatalf("base %q %q", j.BaseBranch, j.BaseRef)
	}
	bare := filepath.Join(state, "repos", j.RepoID+".git")
	cache := t.TempDir()
	work, _, err := gitship.WorkerClone(cache, j.RepoID, bare, j.SnapshotRef, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := gitship.SetBase(cache, j.RepoID, bare, j.BaseRef, j.BaseBranch, work); err != nil {
		t.Fatal(err)
	}
	if got := git(work, "rev-parse", "origin/main"); got != mainSHA {
		t.Fatalf("origin/main is %s, want %s", got, mainSHA)
	}
	if got := git(work, "rev-parse", "--abbrev-ref", "origin/HEAD"); got != "origin/main" {
		t.Fatalf("origin/HEAD -> %s", got)
	}
}

// On a Windows machine where Takt runs as a service of its own account,
// a first try from the home folder runs in a folder of Takt's own (the
// account can't act as the person in theirs), and a project folder that
// would only run --here is refused with why, instead of a job that fails.
func TestShipProjectOnAWindowsServiceInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	own := filepath.Join(t.TempDir(), "here")
	defer func(f func() (string, bool)) { windowsServiceHere = f }(windowsServiceHere)
	windowsServiceHere = func() (string, bool) { return own, true }

	ctx, notes := WithNotes(context.Background())
	j := model.Job{Command: "echo hello", WorkDir: home}
	if _, err := ShipProject(ctx, NewClient(t.TempDir()), nil, &j); err != nil {
		t.Fatal(err)
	}
	if text := strings.Join(notes.Lines(), "\n"); !j.Here || j.WorkDir != own || !strings.Contains(text, "in a folder of Takt's own ("+own+")") {
		t.Fatalf("here=%v dir=%q notes %q", j.Here, j.WorkDir, text)
	}

	for _, dir := range []string{t.TempDir(), gitRepo(t, map[string]string{"README": "x"})} {
		ctx, notes = WithNotes(context.Background())
		j = model.Job{Command: "true", WorkDir: dir}
		_, err := ShipProject(ctx, NewClient(t.TempDir()), nil, &j)
		if err == nil || j.Here || !strings.Contains(err.Error(), "Takt can't run it in your folder as it is here") || len(notes.Lines()) != 0 {
			t.Fatalf("%s: here=%v err %v notes %q", dir, j.Here, err, notes.Lines())
		}
	}
}
