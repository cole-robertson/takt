package coord

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"takt.now/takt/internal/model"
)

// Patterns are relative to the directory the job was submitted from, and
// its artifacts land there, whether that is the repository's root or a
// subdirectory of it; the worker matches from its checkout's root.
func TestArtifactPatternsAreRelativeToTheSubmitDirectory(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("TAKT_CACHE_DIR", cache)
	stateDir := socketDir(t)
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	linkWorker(t, c, "workstation", true)
	m, _, _ := c.store.GetMachine("workstation")

	// The worker's checkout of the job: the repository's root, with an
	// app/ subdirectory, each with renders of its own.
	checkout := func(jobID string) {
		t.Helper()
		root := filepath.Join(cache, "worktrees", "fastframe", jobID)
		for rel, body := range map[string]string{
			"out/root.png":        "root",
			"app/out/sub.png":     "sub",
			"app/out/deep/x.png":  "deep",
			"app/notes.txt":       "notes",
			"elsewhere/other.png": "other",
		} {
			p := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	read := func(dir, rel string) string {
		b, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		return string(b)
	}

	for _, tc := range []struct {
		name, subdir string
		patterns     []string
		want         map[string]string // relative to the submit directory
	}{
		{"root", "", []string{"out/*.png"}, map[string]string{"out/root.png": "root"}},
		{"subdirectory", "app", []string{"out/*.png", "out/*/*.png"}, map[string]string{"out/sub.png": "sub", "out/deep/x.png": "deep"}},
		{"outside the subdirectory", "app", []string{"../elsewhere/*.png"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jobID := "20261202-0000" + tc.name[:2] + "-00aa2415"
			checkout(jobID)
			submitDir := t.TempDir()
			j := model.Job{ID: jobID, RepoID: "fastframe", SnapshotRef: "refs/takt/snap-1", WorkDir: submitDir, WorkSubdir: tc.subdir, Artifacts: tc.patterns}
			files, kept, err := c.collectArtifacts(context.Background(), m, j)
			if err != nil || kept {
				t.Fatalf("collect: %v (kept %v)", err, kept)
			}
			slices.Sort(files)
			var want []string
			for rel, body := range tc.want {
				want = append(want, filepath.FromSlash(rel))
				if got := read(submitDir, rel); got != body {
					t.Errorf("%s in the submit directory is %q, want %q", rel, got, body)
				}
			}
			slices.Sort(want)
			if !slices.Equal(files, want) {
				t.Errorf("wrote %q, want %q", files, want)
			}
			// Nothing doubled under the subdirectory, nothing from outside.
			if tc.subdir != "" {
				if _, err := os.Stat(filepath.Join(submitDir, tc.subdir)); err == nil {
					t.Error("artifacts landed under the subdirectory again")
				}
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(submitDir), "elsewhere")); err == nil {
				t.Error("an artifact outside the submit directory was written")
			}
		})
	}
}

// A VM job's worker matches the same patterns from its checkout's root.
func TestWorkerArtifactPatterns(t *testing.T) {
	j := model.Job{RepoID: "r", SnapshotRef: "refs/takt/snap-1", WorkSubdir: "app", Artifacts: []string{"out/*.png", "./dist/app.zip"}}
	if got := workerArtifactPatterns(j); !slices.Equal(got, []string{"app/out/*.png", "app/dist/app.zip"}) {
		t.Fatalf("%q", got)
	}
	j.WorkSubdir = ""
	if got := workerArtifactPatterns(j); !slices.Equal(got, j.Artifacts) {
		t.Fatalf("root: %q", got)
	}
	// Without a snapshot the job runs in its WorkDir, the submit directory.
	j.WorkSubdir, j.SnapshotRef = "app", ""
	if got := workerArtifactPatterns(j); !slices.Equal(got, j.Artifacts) {
		t.Fatalf("no snapshot: %q", got)
	}
}
