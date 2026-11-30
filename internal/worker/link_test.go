package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestReceiveBundleAndCollectArtifacts(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TAKT_CACHE_DIR", t.TempDir())
	src := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(src, "init", "-q")
	_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("hi"), 0o644)
	run(src, "add", ".")
	run(src, "-c", "commit.gpgsign=false", "commit", "-qm", "x")
	run(src, "update-ref", "refs/takt/snap/j1", "HEAD")
	bundle, err := exec.Command("git", "-C", src, "bundle", "create", "-", "refs/takt/snap/j1").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := receiveBundle("repo1", bytes.NewReader(bundle)); err != nil {
		t.Fatal(err)
	}
	if err := receiveBundle("../evil", bytes.NewReader(nil)); err == nil {
		t.Fatal("accepted a repo id outside the mirrors")
	}

	work := t.TempDir()
	_ = os.MkdirAll(filepath.Join(work, "out"), 0o755)
	_ = os.WriteFile(filepath.Join(work, "out", "report.txt"), []byte("ok"), 0o644)
	_ = os.WriteFile(filepath.Join(work, "skip.log"), []byte("no"), 0o644)
	var buf bytes.Buffer
	if err := collectArtifacts("", "", work, []string{"out/*.txt"}, &buf); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	hdr, err := tar.NewReader(gz).Next()
	if err != nil || hdr.Name != "out/report.txt" {
		t.Fatalf("got %v %v", hdr, err)
	}
}
