package coord

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A cancelled job's log says it is being stopped, and that its processes
// get TERM before they are killed, so whoever reads it knows its cleanup
// had its chance.
func TestCancelSaysTheJobGetsTERMFirst(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.store.UpsertMachine(model.Machine{Name: "box", OS: "linux", Online: true, Cores: 4, MemTotalMB: 8192}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "job.log")
	j := model.Job{ID: "cancel-me", Kind: "push", State: model.StateRunning, Machine: "box", LogPath: logPath, StartedAt: time.Now()}
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	if err := c.Cancel(j.ID, "cancelled by user"); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(logPath)
	if !strings.Contains(string(log), "takt: stopping it (cancelled by user): its processes get TERM now, and whatever is left is killed 10 seconds later") {
		t.Fatalf("log %q", log)
	}
}
