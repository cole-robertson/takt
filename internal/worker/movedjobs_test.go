package worker

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/sysinstall"
)

// A job that ran in the per-user install during the move has no runtime
// directory here: attaching to it says what became of it, at once.
func TestAttachToAJobThatRanDuringTheMove(t *testing.T) {
	dir := t.TempDir()
	state, cache := filepath.Join(dir, "state"), filepath.Join(dir, "cache")
	_ = os.MkdirAll(state, 0o700)
	marker := filepath.Join(dir, "system.json")
	m, _ := json.Marshal(paths.System{Account: "takt", Home: dir, State: state, Cache: cache, Bin: dir})
	_ = os.WriteFile(marker, m, 0o644)
	rec, _ := json.Marshal([]sysinstall.MovedJob{{JobID: "req", Attempt: 0, How: "requeue"}, {JobID: "left", Attempt: 2, How: "left", Detail: "systemctl --user stop takt-runner-left-r2.service"}})
	_ = os.WriteFile(filepath.Join(state, sysinstall.MovedJobsFile), rec, 0o640)
	t.Setenv("TAKT_SYSTEM_MARKER", marker)
	paths.ReloadSystem()
	t.Cleanup(paths.ReloadSystem)

	res, done := Attach(context.Background(), "req", 0, 0, io.Discard)
	if !done || !strings.HasPrefix(res.InfraError, MovedRequeue) {
		t.Fatalf("requeued: %+v %v", res, done)
	}
	res, done = Attach(context.Background(), "left", 2, 0, io.Discard)
	if !done || !strings.HasPrefix(res.InfraError, MovedLeft) || !strings.Contains(res.InfraError, "takt-runner-left-r2") {
		t.Fatalf("left: %+v %v", res, done)
	}
	if _, ok := movedJob("other", 0); ok {
		t.Fatal("a job nobody moved has a record")
	}
}
