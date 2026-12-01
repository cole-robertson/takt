package worker

import (
	"os"
	"path/filepath"
	"testing"
)

// A Windows worker's update brings the person's takt.exe along: Takt's own
// copy beside the builds becomes the new build; a folder without one gets
// none.
func TestUpdateCLIFollowsTheWorker(t *testing.T) {
	dir := t.TempDir()
	build := filepath.Join(dir, "versions", "takt-0.1.0+new.exe")
	_ = os.MkdirAll(filepath.Dir(build), 0o755)
	_ = os.WriteFile(build, []byte("new build"), 0o755)
	if err := updateCLI(dir, build); err != nil || haveFile(filepath.Join(dir, "takt.exe")) {
		t.Fatalf("no takt.exe of Takt's, yet one appeared (%v)", err)
	}
	cli := filepath.Join(dir, "takt.exe")
	_ = os.WriteFile(cli, []byte("old build"), 0o755)
	if err := updateCLI(dir, build); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cli); string(b) != "new build" {
		t.Fatalf("takt.exe is %q", b)
	}
	_ = os.WriteFile(cli+".old-1", nil, 0o755)
	if got := oldCLIs(dir); len(got) != 1 {
		t.Fatalf("set aside: %v", got)
	}
}
