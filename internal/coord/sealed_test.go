package coord

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/secrets"
)

func TestQueuedJobsSealedSecretsSurviveARestart(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("TAKT_STATE_DIR", stateDir)
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := secrets.EnsureWorkerKey(filepath.Join(t.TempDir(), "worker.key"))
	if err != nil {
		t.Fatal(err)
	}
	const secretVal = "restart-proof-secret-value-42"
	ct, err := secrets.Seal(pub, map[string]string{"API_KEY": secretVal})
	if err != nil {
		t.Fatal(err)
	}
	// A job only an offline machine runs never starts here, so it stays
	// queued across the restart.
	if err := c.store.UpsertMachine(model.Machine{Name: "away", OS: "linux", Features: []string{"linux", "no-such-feature"}}); err != nil {
		t.Fatal(err)
	}
	j, err := c.Submit(model.Job{
		Command: "true", Kind: "k", Detached: true,
		SecretNames:   []string{"API_KEY"},
		SealedSecrets: map[string]string{"gpubox": ct, "build-mac": "other-box"},
		Needs:         model.Needs{Cores: 1, MemMB: 128, Features: []string{"no-such-feature"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()

	path := filepath.Join(stateDir, "sealed", j.ID+".json")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("sealed file: %v", err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 { // Windows keeps it private by its folder's ACL
		t.Fatalf("sealed file mode %v, want 0600", st.Mode().Perm())
	}
	if dir, _ := os.Stat(filepath.Dir(path)); runtime.GOOS != "windows" && dir.Mode().Perm() != 0o700 {
		t.Fatalf("sealed dir mode %v, want 0700", dir.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), secretVal) {
		t.Fatal("plaintext secret on disk")
	}
	db, _ := os.ReadFile(filepath.Join(stateDir, "takt.db"))
	if strings.Contains(string(db), ct) {
		t.Fatal("sealed box in the database")
	}

	c2, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if got := c2.sealedSecrets[j.ID]; got["gpubox"] != ct || got["build-mac"] != "other-box" {
		t.Fatalf("sealed secrets not restored: %v", got)
	}
	if err := c2.Cancel(j.ID, "test"); err != nil {
		t.Fatal(err)
	}
	c2.notifyWaiters(func() model.Job { x, _, _ := c2.store.GetJob(j.ID); return x }())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("sealed file should go when the job ends, stat err=%v", err)
	}
	if _, ok := c2.sealedSecrets[j.ID]; ok {
		t.Fatal("sealed secrets kept in memory after the job ended")
	}
}

func TestSealedFilesOfEndedJobsAreRemovedAtStart(t *testing.T) {
	stateDir := t.TempDir()
	dir := filepath.Join(stateDir, "sealed")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "gone.json"), []byte(`{"gpubox":"x"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, ".tmp-123"), []byte(`x`), 0o600)
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("leftover sealed files: %v", entries)
	}
}
