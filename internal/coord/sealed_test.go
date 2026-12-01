package coord

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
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
		SealedSecrets: map[string]string{"away": ct, "build-mac": "other-box"},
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
	if got := c2.sealedSecrets[j.ID]; got["away"] != ct || got["build-mac"] != "other-box" {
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

// A job submitted while the coordinator still ran its own machine's jobs as
// "local" holds its secrets sealed under that name. The coordinator
// restarts (a deploy) while the job waits; its own worker then joins under
// the machine's real name and takes "local" over. The job's attempt there
// must still get its secret, not fail with it "missing" (Chat with Work's
// system tests shard, 1 December).
func TestAJobQueuedAcrossTheMoveFromLocalGetsItsSecret(t *testing.T) {
	hostJobs(t)
	stateDir := t.TempDir()
	t.Setenv("TAKT_STATE_DIR", stateDir) // the in-process worker's key lives here
	pub, err := secrets.EnsureWorkerKey(secrets.DefaultWorkerKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	const secretVal = "a-rails-master-key-of-32-bytes!!"
	ct, err := secrets.Seal(pub, map[string]string{"RAILS_MASTER_KEY": secretVal})
	if err != nil {
		t.Fatal(err)
	}

	c1, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := c1.store.UpsertMachine(model.Machine{Name: legacyLocal, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Cores: 4, MemTotalMB: 16384, PubKey: pub}); err != nil {
		t.Fatal(err)
	}
	j, err := c1.Submit(model.Job{
		Command:       secretLenCommand,
		Kind:          "secret-across-restart",
		Detached:      true,
		SecretNames:   []string{"RAILS_MASTER_KEY"},
		SealedSecrets: map[string]string{legacyLocal: ct},
		Needs:         model.Needs{Cores: 1, MemMB: 256},
	})
	if err != nil {
		t.Fatal(err)
	}
	c1.Close()

	c2, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.StartLoops()
	linkWorker(t, c2, "workstation", true)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done, err := c2.Wait(ctx, j.ID)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if done.State != model.StateDone || done.ExitCode != 0 || done.Machine != "workstation" {
		log, _ := os.ReadFile(done.LogPath)
		t.Fatalf("expected done/0 on workstation, got %s/%d on %q (reason=%q)\n%s", done.State, done.ExitCode, done.Machine, done.Reason, log)
	}
	checkSecretSeen(t, stateDir, done, len(secretVal), secretVal)
}

// The coordinator restarts while a job runs; the job's process is gone
// when it comes back, so the job goes back to the queue and runs again on
// another machine. That attempt gets its secret from the boxes kept across
// the restart: nothing the submitter sent lived only in memory.
func TestARetryAfterACoordinatorRestartMidJobGetsItsSecret(t *testing.T) {
	hostJobs(t)
	stateDir := t.TempDir()
	t.Setenv("TAKT_STATE_DIR", stateDir) // the in-process workers' key lives here
	pub, err := secrets.EnsureWorkerKey(secrets.DefaultWorkerKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	const secretVal = "a-rails-master-key-of-32-bytes!!"
	ct, err := secrets.Seal(pub, map[string]string{"RAILS_MASTER_KEY": secretVal})
	if err != nil {
		t.Fatal(err)
	}

	c1, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	j, err := c1.Submit(model.Job{
		Command:       secretLenCommand,
		Kind:          "secret-retry-across-restart",
		Detached:      true,
		SecretNames:   []string{"RAILS_MASTER_KEY"},
		SealedSecrets: map[string]string{"gpubox": ct, "buildbox": ct},
		Needs:         model.Needs{Cores: 1, MemMB: 256},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mid-job: its attempt on gpubox is running when the coordinator stops,
	// and doesn't outlive it.
	j, _, _ = c1.store.GetJob(j.ID)
	j.State, j.Machine, j.StartedAt = model.StateRunning, "gpubox", time.Now()
	if err := c1.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	c1.Close()

	c2, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	linkWorker(t, c2, "buildbox", false)
	linkWorker(t, c2, "gpubox", false)
	c2.StartLoops()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done, err := c2.Wait(ctx, j.ID)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if done.State != model.StateDone || done.ExitCode != 0 {
		t.Fatalf("expected done/0 on its retry, got %s/%d (reason=%q)", done.State, done.ExitCode, done.Reason)
	}
	if done.Machine != "buildbox" || done.Retries != 1 {
		t.Fatalf("expected a retry on buildbox, got machine %q, retries %d", done.Machine, done.Retries)
	}
	checkSecretSeen(t, stateDir, done, len(secretVal), secretVal)
}

// checkSecretSeen checks, by its length only, that job done saw its secret,
// that the value never reached its log, and that its boxes went at its end.
func checkSecretSeen(t *testing.T, stateDir string, done model.Job, wantLen int, secretVal string) {
	t.Helper()
	logBytes, _ := os.ReadFile(done.LogPath)
	if want := fmt.Sprintf("secret-len=%d", wantLen); !strings.Contains(string(logBytes), want) {
		t.Fatalf("the job didn't see its secret: want %q in its log", want)
	}
	if strings.Contains(string(logBytes), secretVal) {
		t.Fatal("secret value leaked into the job log")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "sealed", done.ID+".json")); !os.IsNotExist(err) {
		t.Fatalf("sealed file should go when the job ends, stat err=%v", err)
	}
}

// secretLenCommand prints the length of the job's RAILS_MASTER_KEY, never
// its value.
const secretLenCommand = `printf 'secret-len=%d\n' "$(printf %s "$RAILS_MASTER_KEY" | wc -c)"`

// A job's secrets are sealed to the machines in the fleet when it is
// submitted. A machine that joins later holds no box of them: the job
// waits for one that does, saying why, rather than start where it can't
// open them; and when no machine with a box is left to run it, it fails
// at once with that reason.
func TestAJobRunsOnlyWhereItsSecretsWereSealed(t *testing.T) {
	hostJobs(t)
	stateDir := t.TempDir()
	t.Setenv("TAKT_STATE_DIR", stateDir) // the in-process workers' key lives here
	pub, err := secrets.EnsureWorkerKey(secrets.DefaultWorkerKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	const secretVal = "a-rails-master-key-of-32-bytes!!"
	ct, err := secrets.Seal(pub, map[string]string{"RAILS_MASTER_KEY": secretVal})
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	linkWorker(t, c, "gpubox", false)
	linkWorker(t, c, "newbox", false)
	if _, err := c.StopUsing("gpubox", true); err != nil {
		t.Fatal(err)
	}
	c.StartLoops()

	submit := func() (model.Job, error) {
		return c.Submit(model.Job{
			Command: secretLenCommand, Kind: "sealed-placement", Detached: true,
			SecretNames:   []string{"RAILS_MASTER_KEY"},
			SealedSecrets: map[string]string{"gpubox": ct}, // sealed before newbox joined
			Needs:         model.Needs{Cores: 1, MemMB: 256},
		})
	}
	j, err := submit()
	if err != nil {
		t.Fatal(err)
	}
	want := sched.UnsealedFor("newbox")
	var last string
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(last, want) {
		if time.Now().After(deadline) {
			got, _, _ := c.store.GetJob(j.ID)
			t.Fatalf("wait reason %q, want it to say %q (job %s on %q)", last, want, got.State, got.Machine)
		}
		time.Sleep(50 * time.Millisecond)
		st, _ := c.Status()
		for _, q := range st.Queued {
			if q.ID == j.ID {
				last = q.WaitReason
			}
		}
	}
	if got, _, _ := c.store.GetJob(j.ID); got.State != model.StateQueued {
		t.Fatalf("it should wait for gpubox, not run on newbox: %s on %q", got.State, got.Machine)
	}

	if _, err := c.StopUsing("gpubox", false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if done.State != model.StateDone || done.Machine != "gpubox" {
		t.Fatalf("expected done on gpubox, got %s on %q (reason=%q)", done.State, done.Machine, done.Reason)
	}
	checkSecretSeen(t, stateDir, done, len(secretVal), secretVal)

	// gpubox goes while a job sealed for it waits: nothing can run it.
	if _, err := c.StopUsing("gpubox", true); err != nil {
		t.Fatal(err)
	}
	j2, err := submit()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveMachine("gpubox"); err != nil {
		t.Fatal(err)
	}
	failed, err := c.Wait(ctx, j2.ID)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if failed.State != model.StateFailed || failed.Reason != want {
		t.Fatalf("expected it failed with %q, got %s (reason=%q)", want, failed.State, failed.Reason)
	}
	if log, _ := os.ReadFile(failed.LogPath); !strings.Contains(string(log), want) {
		t.Fatal("its log doesn't say why it failed")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "sealed", j2.ID+".json")); !os.IsNotExist(err) {
		t.Fatalf("sealed file should go when the job ends, stat err=%v", err)
	}

	// And one submitted now is refused outright.
	if _, err := submit(); err == nil || err.Error() != want {
		t.Fatalf("expected the submit refused with %q, got %v", want, err)
	}
}
