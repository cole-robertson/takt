package coord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/secrets"
)

func TestDetachedJobsSurviveCoordinatorRestart(t *testing.T) {
	stateDir := t.TempDir()
	binPath := filepath.Join(t.TempDir(), "takt")
	build := exec.Command("go", "build", "-o", binPath, "../../cmd/takt")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build takt binary: %v\n%s", err, string(out))
	}
	t.Setenv("TAKT_WORKER_BIN", binPath)

	c1, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	c1.StartLoops()

	// Job 1: runs ~3s across the coordinator restart (prints before and after, records start count).
	startsFile := filepath.Join(t.TempDir(), "starts.txt")
	j1, err := c1.Submit(model.Job{
		Command:  fmt.Sprintf("echo start >> %q; echo before-restart-1; sleep 3; echo after-restart-1", startsFile),
		Kind:     "reattach-long",
		Priority: model.PriorityShip,
		Detached: true,
		NoCache:  true,
		Needs:    model.Needs{Cores: 1, MemMB: 256},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Job 2: finishes WHILE the coordinator is stopped (~1.5s total).
	j2, err := c1.Submit(model.Job{
		Command:  "echo before-restart-2; sleep 1.5; echo finished-while-down-2",
		Kind:     "reattach-short",
		Priority: model.PriorityShip,
		Detached: true,
		NoCache:  true,
		Needs:    model.Needs{Cores: 1, MemMB: 256},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wait until both jobs are running and have emitted their first line.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		g1, _, _ := c1.store.GetJob(j1.ID)
		g2, _, _ := c1.store.GetJob(j2.ID)
		b1, _ := os.ReadFile(g1.LogPath)
		b2, _ := os.ReadFile(g2.LogPath)
		if g1.State == model.StateRunning && g2.State == model.StateRunning &&
			strings.Contains(string(b1), "before-restart-1") &&
			strings.Contains(string(b2), "before-restart-2") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Simulate coordinator restart mid-run (no drain!).
	c1.Close()

	// Stay down for 2s so j2 finishes while the coordinator is completely down.
	time.Sleep(2 * time.Second)

	c2, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.StartLoops()

	// Verify status immediately shows j1 still running right after restart.
	if st, serr := c2.Status(); serr == nil {
		foundJ1 := false
		for _, r := range st.Running {
			if r.ID == j1.ID {
				foundJ1 = true
			}
		}
		if !foundJ1 {
			t.Logf("note: j1 already transitioned before Status() check")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	done1, err := c2.Wait(ctx, j1.ID)
	if err != nil {
		t.Fatalf("wait j1: %v", err)
	}
	done2, err := c2.Wait(ctx, j2.ID)
	if err != nil {
		t.Fatalf("wait j2: %v", err)
	}

	// Verify j1 was started exactly ONCE (no second start after restart).
	startsBytes, _ := os.ReadFile(startsFile)
	if n := strings.Count(string(startsBytes), "start"); n != 1 {
		t.Fatalf("expected j1 to start exactly once across restart, got %d starts", n)
	}

	if done1.State != model.StateDone || done1.ExitCode != 0 {
		t.Fatalf("j1 expected done/0, got %s/%d (reason=%q)", done1.State, done1.ExitCode, done1.Reason)
	}
	if done2.State != model.StateDone || done2.ExitCode != 0 {
		t.Fatalf("j2 expected done/0, got %s/%d (reason=%q)", done2.State, done2.ExitCode, done2.Reason)
	}

	log1, _ := os.ReadFile(done1.LogPath)
	log2, _ := os.ReadFile(done2.LogPath)
	if !strings.Contains(string(log1), "before-restart-1") || !strings.Contains(string(log1), "after-restart-1") {
		t.Fatalf("j1 log incomplete: %q", string(log1))
	}
	if strings.Count(string(log1), "before-restart-1") != 1 {
		t.Fatalf("j1 log duplicated pre-restart output: %q", string(log1))
	}
	if !strings.Contains(string(log2), "before-restart-2") || !strings.Contains(string(log2), "finished-while-down-2") {
		t.Fatalf("j2 log incomplete: %q", string(log2))
	}
}

func TestRefusesToStartJobWithMissingSecretAfterRestart(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Simulate a queued job persisted across restart whose in-memory SealedSecrets are gone.
	j := model.Job{
		ID:          "j-secret-lost",
		Command:     "echo should-never-run",
		Kind:        "secret-test",
		Priority:    model.PriorityShip,
		State:       model.StateRunning,
		Machine:     "local",
		SecretNames: []string{"RAILS_MASTER_KEY"},
		LogPath:     filepath.Join(c.logsDir, "j-secret-lost.log"),
		Needs:       model.Needs{Cores: 1, MemMB: 256},
		CreatedAt:   time.Now(),
		StartedAt:   time.Now(),
	}
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	local, _, _ := c.store.GetMachine("local")
	c.runJob(j, local)

	got, _, _ := c.store.GetJob(j.ID)
	if got.State != model.StateLost || got.WasteCause != "infra" {
		t.Fatalf("expected StateLost/infra, got %s/%s", got.State, got.WasteCause)
	}
	if !strings.Contains(got.Reason, "RAILS_MASTER_KEY") || !strings.Contains(got.Reason, "resubmit") {
		t.Fatalf("unexpected reason: %q", got.Reason)
	}
}

func TestFromFileSecretArrivesByteIdentical(t *testing.T) {
	stateDir := t.TempDir()
	binPath := filepath.Join(t.TempDir(), "takt")
	if out, err := exec.Command("go", "build", "-o", binPath, "../../cmd/takt").CombinedOutput(); err != nil {
		t.Fatalf("build takt binary: %v\n%s", err, string(out))
	}
	t.Setenv("TAKT_WORKER_BIN", binPath)

	// Write a 32-byte hex key with a trailing newline (exact shape of Rails config/master.key).
	repoDir := t.TempDir()
	rawKey := "0123456789abcdef0123456789abcdef"
	if err := os.MkdirAll(filepath.Join(repoDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "config", "master.key"), []byte(rawKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "takt.toml"), []byte("[secrets]\nTEST_MASTER_KEY = { from_file = \"config/master.key\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(filepath.Join(repoDir, "takt.toml"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := cfg.ResolveSecrets(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain["TEST_MASTER_KEY"]) != 32 {
		t.Fatalf("expected trimmed 32-byte secret, got %d bytes", len(plain["TEST_MASTER_KEY"]))
	}

	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.StartLoops()

	local, ok, _ := c.store.GetMachine("local")
	if !ok || local.PubKey == "" {
		t.Fatalf("local worker missing pubkey")
	}
	ct, err := secrets.Seal(local.PubKey, plain)
	if err != nil {
		t.Fatalf("seal secret: %v", err)
	}

	sum := sha256.Sum256([]byte(rawKey))
	wantHash := hex.EncodeToString(sum[:])

	j, err := c.Submit(model.Job{
		Command:       `printf "len=%d sha256=%s\n" "$(printf %s "$TEST_MASTER_KEY" | wc -c)" "$(printf %s "$TEST_MASTER_KEY" | sha256sum | awk '{print $1}')"`,
		Kind:          "secret-roundtrip",
		Priority:      model.PriorityShip,
		Detached:      true,
		NoCache:       true,
		SecretNames:   []string{"TEST_MASTER_KEY"},
		SealedSecrets: map[string]string{"local": ct},
		Needs:         model.Needs{Cores: 1, MemMB: 256},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if done.State != model.StateDone || done.ExitCode != 0 {
		t.Fatalf("expected done/0, got %s/%d (reason=%q)", done.State, done.ExitCode, done.Reason)
	}
	logBytes, _ := os.ReadFile(done.LogPath)
	wantLine := fmt.Sprintf("len=32 sha256=%s", wantHash)
	if !strings.Contains(string(logBytes), wantLine) {
		t.Fatalf("secret mismatch in job output: want %q, got %q", wantLine, string(logBytes))
	}
	if strings.Contains(string(logBytes), rawKey) {
		t.Fatalf("secret value leaked into job log")
	}
}
