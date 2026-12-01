package coord

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func artifactsTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

// On a system install the coordinator, Takt's own account, can't write
// into the submitter's home: it keeps the artifacts, never touching the
// checkout, and the client, running as the person, writes them there.
func TestArtifactsKeptForTheClientWhenTheServiceCantWriteTheHome(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a folder this process can't write")
	}
	stateDir := socketDir(t)
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.alwaysKeepArtifacts = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = c.ServeUnix(ctx) }()
	time.Sleep(100 * time.Millisecond)

	checkout := t.TempDir()
	j := model.Job{ID: "20261201-190411-d0c5fd09", WorkDir: checkout, Artifacts: []string{"gallery/*/tiles/*"}}
	data := artifactsTar(t, map[string]string{"gallery/sheets/tiles/a.png": "png-a", "../escape": "no", "gallery/sheets/tiles/b.png": "png-b"})

	// The service: the checkout is a home it may not write.
	if err := os.Chmod(checkout, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(checkout, 0o700)
	if !c.keepsArtifacts(j) {
		t.Fatal("a system install's coordinator would write into the home")
	}
	files, err := c.keepArtifacts(j.ID, data)
	slices.Sort(files)
	if err != nil || !slices.Equal(files, []string{"gallery/sheets/tiles/a.png", "gallery/sheets/tiles/b.png"}) {
		t.Fatalf("kept %q, %v", files, err)
	}
	if entries, _ := os.ReadDir(checkout); len(entries) != 0 {
		t.Fatalf("the service wrote into the checkout: %v", entries)
	}

	// The client, as the person, writes them there.
	if err := os.Chmod(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	client := NewClient(stateDir)
	written, err := client.DeliverArtifacts(ctx, j)
	slices.Sort(written)
	if err != nil || len(written) != 2 {
		t.Fatalf("delivered %q, %v", written, err)
	}
	if b, _ := os.ReadFile(filepath.Join(checkout, "gallery", "sheets", "tiles", "b.png")); string(b) != "png-b" {
		t.Fatalf("b.png is %q", b)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(checkout), "escape")); err == nil {
		t.Fatal("a path outside the checkout was written")
	}
	// Delivered once: the coordinator's copy is gone.
	if again, err := client.DeliverArtifacts(ctx, j); err != nil || len(again) != 0 {
		t.Fatalf("delivered twice: %q, %v", again, err)
	}
	if _, err := os.Stat(c.artifactPath(j.ID)); err == nil {
		t.Fatal("the kept artifacts are still there")
	}
}

// A per-user coordinator writes them itself, as before: nothing waits.
func TestArtifactsWrittenByAPerUserCoordinator(t *testing.T) {
	c := &Coordinator{stateDir: t.TempDir()}
	if c.keepsArtifacts(model.Job{WorkDir: "/w"}) {
		t.Fatal("a per-user coordinator keeps artifacts")
	}
	if !c.keepsArtifacts(model.Job{WorkDir: "/w", Submitter: "laptop"}) {
		t.Fatal("artifacts for a job from another machine aren't kept for its client")
	}
	dir := t.TempDir()
	written, err := writeArtifacts(dir, artifactsTar(t, map[string]string{"renders/demo.mp4": "mp4"}))
	if err != nil || len(written) != 1 {
		t.Fatalf("%q %v", written, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "renders", "demo.mp4")); string(b) != "mp4" {
		t.Fatalf("%q", b)
	}
}
