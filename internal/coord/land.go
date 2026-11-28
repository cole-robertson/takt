package coord

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/secrets"
)

// SubmitRequest wraps model.Job with in-memory sealed secrets (never persisted).
type SubmitRequest struct {
	model.Job
	SealedSecrets map[string]string `json:"sealed_secrets,omitempty"`
}

// LandRequest is sent by `takt land` to queue a branch for landing.
type LandRequest struct {
	RepoRoot string `json:"repo_root"`
	Branch   string `json:"branch"`
	HeadSHA  string `json:"head_sha"`
	Worktree string `json:"worktree"`
}

// shipBundleOverSSH streams a git bundle for j.SnapshotRef from the coordinator's
// bare repo directly into the remote worker's OS cache mirror over the existing SSH pool.
func (c *Coordinator) shipBundleOverSSH(ctx context.Context, m model.Machine, j model.Job) error {
	bareRepo := filepath.Join(c.stateDir, "repos", j.RepoID+".git")
	bundleCmd := exec.CommandContext(ctx, "git", "-C", bareRepo, "bundle", "create", "-", j.SnapshotRef)
	var bundleBuf, errBuf bytes.Buffer
	bundleCmd.Stdout = &bundleBuf
	bundleCmd.Stderr = &errBuf
	if err := bundleCmd.Run(); err != nil {
		return fmt.Errorf("create bundle: %w (%s)", err, strings.TrimSpace(errBuf.String()))
	}

	var remoteCmd string
	if m.OS == "darwin" {
		remoteCmd = fmt.Sprintf(
			`sh -c 'dir="$HOME/Library/Caches/takt/mirrors/%s.git"; mkdir -p "$dir"; [ -f "$dir/HEAD" ] || git -C "$dir" init --bare -q; tmp=$(mktemp); cat > "$tmp"; git -C "$dir" fetch --force -q "$tmp" "%s:%s"; rc=$?; rm -f "$tmp"; exit $rc'`,
			j.RepoID, j.SnapshotRef, j.SnapshotRef,
		)
	} else {
		remoteCmd = fmt.Sprintf(
			`sh -c 'dir="${XDG_CACHE_HOME:-$HOME/.cache}/takt/mirrors/%s.git"; mkdir -p "$dir"; [ -f "$dir/HEAD" ] || git -C "$dir" init --bare -q; tmp=$(mktemp); cat > "$tmp"; git -C "$dir" fetch --force -q "$tmp" "%s:%s"; rc=$?; rm -f "$tmp"; exit $rc'`,
			j.RepoID, j.SnapshotRef, j.SnapshotRef,
		)
	}
	var stderr bytes.Buffer
	if err := c.sshPool.Run(ctx, m.SSHHost, remoteCmd, bytes.NewReader(bundleBuf.Bytes()), nil, &stderr); err != nil {
		return fmt.Errorf("unbundle on %s: %w (%s)", m.Name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (c *Coordinator) triggerLand() {
	select {
	case c.landCh <- struct{}{}:
	default:
	}
}

// EnqueueLand validates commits on the branch and adds an entry to the SQLite land queue.
func (c *Coordinator) EnqueueLand(req LandRequest) (model.LandEntry, error) {
	if req.RepoRoot == "" || req.HeadSHA == "" {
		return model.LandEntry{}, fmt.Errorf("repo_root and head_sha are required")
	}
	cfg, _, err := config.FindAndLoad(req.Worktree)
	if err != nil {
		return model.LandEntry{}, err
	}
	targetBranch := "main"
	if cfg != nil && cfg.Land.Branch != "" {
		targetBranch = cfg.Land.Branch
	}

	// Validate commits since origin/<targetBranch>: single parent, no forbidden trailers.
	if err := validateCommitsForLand(req.Worktree, "origin/"+targetBranch, req.HeadSHA); err != nil {
		return model.LandEntry{}, err
	}

	// Supersede any existing waiting entry for the same (repo, branch, worktree).
	existing, _ := c.store.ListLandEntries(req.RepoRoot, 100)
	for _, e := range existing {
		if e.Status == "waiting" && e.Branch == req.Branch && e.Worktree == req.Worktree {
			e.Status = "cancelled"
			e.Message = "superseded by newer takt land"
			e.FinishedAt = time.Now()
			_ = c.store.SaveLandEntry(e)
			c.notifyLandWaiters(e)
		}
	}

	id := newJobID()
	entry := model.LandEntry{
		ID:        id,
		RepoRoot:  req.RepoRoot,
		Branch:    req.Branch,
		HeadSHA:   req.HeadSHA,
		Worktree:  req.Worktree,
		Status:    "waiting",
		LogPath:   filepath.Join(c.logsDir, "land-"+id+".log"),
		CreatedAt: time.Now(),
	}
	if err := c.store.SaveLandEntry(entry); err != nil {
		return model.LandEntry{}, err
	}
	c.triggerLand()
	return entry, nil
}

func (c *Coordinator) ListLand(repoRoot string) ([]model.LandEntry, error) {
	return c.store.ListLandEntries(repoRoot, 50)
}

func (c *Coordinator) CancelLand(target string) error {
	entries, err := c.store.ListLandEntries("", 100)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if (e.ID == target || e.Branch == target) && e.Status == "waiting" {
			e.Status = "cancelled"
			e.Message = "cancelled by user"
			e.FinishedAt = time.Now()
			if err := c.store.SaveLandEntry(e); err != nil {
				return err
			}
			c.notifyLandWaiters(e)
			return nil
		}
	}
	return fmt.Errorf("no waiting land entry matching %q", target)
}

func (c *Coordinator) FrontLand(target string) error {
	entries, err := c.store.ListLandEntries("", 100)
	if err != nil {
		return err
	}
	maxOrder := 0
	for _, e := range entries {
		if e.FrontOrder > maxOrder {
			maxOrder = e.FrontOrder
		}
	}
	for _, e := range entries {
		if (e.ID == target || e.Branch == target) && e.Status == "waiting" {
			e.FrontOrder = maxOrder + 1
			return c.store.SaveLandEntry(e)
		}
	}
	return fmt.Errorf("no waiting land entry matching %q", target)
}

func (c *Coordinator) WaitLand(ctx context.Context, id string) (model.LandEntry, error) {
	c.mu.Lock()
	e, ok, err := c.store.GetLandEntry(id)
	if err != nil {
		c.mu.Unlock()
		return model.LandEntry{}, err
	}
	if !ok {
		c.mu.Unlock()
		return model.LandEntry{}, fmt.Errorf("land entry %s not found", id)
	}
	if e.Status != "waiting" && e.Status != "running" {
		c.mu.Unlock()
		return e, nil
	}
	ch := make(chan model.LandEntry, 1)
	c.landWaiters[id] = append(c.landWaiters[id], ch)
	c.mu.Unlock()

	select {
	case done := <-ch:
		return done, nil
	case <-ctx.Done():
		return model.LandEntry{}, ctx.Err()
	}
}

func (c *Coordinator) notifyLandWaiters(e model.LandEntry) {
	c.mu.Lock()
	chans := c.landWaiters[e.ID]
	delete(c.landWaiters, e.ID)
	c.mu.Unlock()
	for _, ch := range chans {
		select {
		case ch <- e:
		default:
		}
	}
}

func (c *Coordinator) landLoop() {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-c.landCh:
			c.processLandQueue()
		case <-t.C:
			c.processLandQueue()
		}
	}
}

func (c *Coordinator) processLandQueue() {
	entries, err := c.store.ListLandEntries("", 100)
	if err != nil {
		return
	}
	byRepo := map[string][]model.LandEntry{}
	for _, e := range entries {
		if e.Status == "waiting" {
			byRepo[e.RepoRoot] = append(byRepo[e.RepoRoot], e)
		}
	}
	for repoRoot, batch := range byRepo {
		c.landBatch(repoRoot, batch)
	}
}

func (c *Coordinator) landBatch(repoRoot string, batch []model.LandEntry) {
	if len(batch) == 0 {
		return
	}
	cfg, _, err := config.FindAndLoad(repoRoot)
	if err != nil || cfg == nil || len(cfg.CI.Halves) == 0 {
		msg := "missing takt.toml with [[ci.halves]]"
		if err != nil {
			msg = err.Error()
		}
		for _, e := range batch {
			e.Status = "failed"
			e.Message = msg
			e.FinishedAt = time.Now()
			_ = c.store.SaveLandEntry(e)
			c.notifyLandWaiters(e)
		}
		return
	}
	targetBranch := cfg.Land.Branch
	if targetBranch == "" {
		targetBranch = "main"
	}

	// Mark batch running.
	for i := range batch {
		batch[i].Status = "running"
		_ = c.store.SaveLandEntry(batch[i])
	}

	repoID := gitship.RepoID(repoRoot)
	landDir := filepath.Join(gitship.WorkerCacheDir(), "land", repoID)
	if err := prepareLandWorktree(repoRoot, landDir, targetBranch); err != nil {
		for _, e := range batch {
			e.Status = "failed"
			e.Message = "prepare land worktree: " + err.Error()
			e.FinishedAt = time.Now()
			_ = c.store.SaveLandEntry(e)
			c.notifyLandWaiters(e)
		}
		return
	}

	// Apply each entry's commits cleanly onto origin/<targetBranch>.
	var applied []model.LandEntry
	for _, e := range batch {
		if err := applyEntryCommits(landDir, targetBranch, e); err != nil {
			e.Status = "conflict"
			e.Message = fmt.Sprintf("rebase/cherry-pick conflict on %s: %v", targetBranch, err)
			e.FinishedAt = time.Now()
			_ = c.store.SaveLandEntry(e)
			c.notifyLandWaiters(e)
			_ = exec.Command("git", "-C", landDir, "cherry-pick", "--abort").Run()
			continue
		}
		applied = append(applied, e)
	}
	if len(applied) == 0 {
		return
	}

	headBytes, err := exec.Command("git", "-C", landDir, "rev-parse", "HEAD").Output()
	if err != nil {
		return
	}
	combinedSHA := strings.TrimSpace(string(headBytes))

	// Run CI halves from takt.toml across fitting machines at PriorityShip.
	passed, failedHalf, failedMachine, failSummary := c.runLandCI(repoRoot, landDir, repoID, combinedSHA, cfg)
	if passed {
		// Push green combined head to origin/<targetBranch>.
		pushCmd := exec.Command("git", "-C", landDir, "push", "--no-verify", "origin", combinedSHA+":"+targetBranch)
		if out, err := pushCmd.CombinedOutput(); err != nil {
			for _, e := range applied {
				e.Status = "failed"
				e.Message = fmt.Sprintf("push failed: %s", strings.TrimSpace(string(out)))
				e.FinishedAt = time.Now()
				_ = c.store.SaveLandEntry(e)
				c.notifyLandWaiters(e)
			}
			return
		}
		if cfg.Land.Signoff {
			_ = exec.Command("gh", "signoff").Run()
		}
		for _, e := range applied {
			e.Status = "landed"
			e.LandedSHA = combinedSHA
			e.Message = fmt.Sprintf("landed %s", combinedSHA[:9])
			e.FinishedAt = time.Now()
			_ = c.store.SaveLandEntry(e)
			c.notifyLandWaiters(e)
		}
		return
	}

	// Batch failed: bisect if >1 entry.
	if len(applied) > 1 {
		mid := len(applied) / 2
		for i := range applied {
			applied[i].Status = "waiting"
			_ = c.store.SaveLandEntry(applied[i])
		}
		c.landBatch(repoRoot, applied[:mid])
		c.landBatch(repoRoot, applied[mid:])
		return
	}

	// Single entry failed: rerun the failing half ONCE on another machine to detect flaky tests.
	if failedHalf != nil && failedMachine != "" {
		rerunPassed := c.rerunLandHalfElsewhere(repoRoot, landDir, repoID, combinedSHA, cfg, *failedHalf, failedMachine)
		if rerunPassed {
			pushCmd := exec.Command("git", "-C", landDir, "push", "--no-verify", "origin", combinedSHA+":"+targetBranch)
			if out, err := pushCmd.CombinedOutput(); err == nil {
				if cfg.Land.Signoff {
					_ = exec.Command("gh", "signoff").Run()
				}
				e := applied[0]
				e.Status = "landed"
				e.LandedSHA = combinedSHA
				e.Message = fmt.Sprintf("landed %s (flaky rerun passed for %s)", combinedSHA[:9], failedHalf.Name)
				e.FinishedAt = time.Now()
				_ = c.store.SaveLandEntry(e)
				c.notifyLandWaiters(e)
				return
			} else {
				failSummary = "push after flaky rerun failed: " + strings.TrimSpace(string(out))
			}
		}
	}

	e := applied[0]
	e.Status = "failed"
	e.Message = fmt.Sprintf("failed: %s, real", failSummary)
	e.FinishedAt = time.Now()
	_ = c.store.SaveLandEntry(e)
	c.notifyLandWaiters(e)
}

func (c *Coordinator) runLandCI(repoRoot, landDir, repoID, combinedSHA string, cfg *config.Config) (bool, *config.CIHalf, string, string) {
	bareRepo := filepath.Join(c.stateDir, "repos", repoID+".git")
	snapRef := "refs/takt/land-" + combinedSHA[:12]
	if err := gitship.PushSnapshot(landDir, bareRepo, snapRef, combinedSHA); err != nil {
		return false, nil, "", "push snapshot: " + err.Error()
	}
	envHash, _ := cfg.PrepareInputsHash(landDir)
	sealedByMachine := c.sealProjectSecrets(repoRoot, cfg)
	groupID := "land-" + combinedSHA[:12] + "-" + newJobID()

	type submitted struct {
		half config.CIHalf
		job  model.Job
	}
	var subs []submitted
	for _, half := range cfg.CI.Halves {
		features := append([]string(nil), cfg.Services...)
		features = append(features, half.Services...)
		features = append(features, half.Features...)
		j := model.Job{
			Command:       half.Command,
			WorkDir:       landDir,
			RepoID:        repoID,
			SnapshotRef:   snapRef,
			GitCommit:     combinedSHA,
			PrepareCmd:    cfg.Prepare,
			EnvHash:       envHash,
			Kind:          repoID + "-" + half.Name,
			Priority:      model.PriorityShip,
			GroupID:       groupID,
			FailFast:      true,
			NoCache:       true,
			SealedSecrets: sealedByMachine,
			Needs: model.Needs{
				Cores:    half.Cores,
				MemMB:    parseMemMBSimple(half.Mem, 4096),
				Features: features,
			},
		}
		out, err := c.Submit(j)
		if err != nil {
			return false, &half, "", half.Name + ": " + err.Error()
		}
		subs = append(subs, submitted{half: half, job: out})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	for _, s := range subs {
		done, err := c.Wait(ctx, s.job.ID)
		if err != nil || done.State != model.StateDone || done.ExitCode != 0 {
			h := s.half
			return false, &h, done.Machine, fmt.Sprintf("%s on %s (exit %d)", h.Name, done.Machine, done.ExitCode)
		}
	}
	return true, nil, "", ""
}

func (c *Coordinator) rerunLandHalfElsewhere(repoRoot, landDir, repoID, combinedSHA string, cfg *config.Config, half config.CIHalf, excludeMachine string) bool {
	snapRef := "refs/takt/land-" + combinedSHA[:12]
	envHash, _ := cfg.PrepareInputsHash(landDir)
	sealedByMachine := c.sealProjectSecrets(repoRoot, cfg)
	features := append([]string(nil), cfg.Services...)
	features = append(features, half.Services...)
	features = append(features, half.Features...)
	j := model.Job{
		Command:       half.Command,
		WorkDir:       landDir,
		RepoID:        repoID,
		SnapshotRef:   snapRef,
		GitCommit:     combinedSHA,
		PrepareCmd:    cfg.Prepare,
		EnvHash:       envHash,
		Kind:          repoID + "-" + half.Name,
		Priority:      model.PriorityShip,
		NoCache:       true,
		TriedMachines: []string{excludeMachine},
		SealedSecrets: sealedByMachine,
		Needs: model.Needs{
			Cores:    half.Cores,
			MemMB:    parseMemMBSimple(half.Mem, 4096),
			Features: features,
		},
	}
	out, err := c.Submit(j)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, out.ID)
	return err == nil && done.State == model.StateDone && done.ExitCode == 0
}

func (c *Coordinator) sealProjectSecrets(repoRoot string, cfg *config.Config) map[string]string {
	plain, err := cfg.ResolveSecrets(repoRoot)
	if err != nil || len(plain) == 0 {
		return nil
	}
	machines, err := c.store.ListMachines()
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(machines))
	for _, m := range machines {
		if m.PubKey != "" {
			if ct, err := secrets.Seal(m.PubKey, plain); err == nil && ct != "" {
				out[m.Name] = ct
			}
		}
	}
	return out
}

func validateCommitsForLand(worktree, baseRef, headSHA string) error {
	out, err := exec.Command("git", "-C", worktree, "rev-list", "--parents", baseRef+".."+headSHA).Output()
	if err != nil {
		return fmt.Errorf("list commits %s..%s: %w", baseRef, headSHA, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		return fmt.Errorf("no commits ahead of %s", baseRef)
	}
	for _, line := range lines {
		parts := strings.Fields(line)
		if len(parts) > 2 {
			return fmt.Errorf("merge commit %s not allowed (rebase instead)", parts[0][:9])
		}
		sha := parts[0]
		msgOut, _ := exec.Command("git", "-C", worktree, "log", "-1", "--format=%B", sha).Output()
		msg := string(msgOut)
		if strings.Contains(msg, "Co-Authored-By:") || strings.Contains(msg, "Generated with") {
			return fmt.Errorf("commit %s contains forbidden trailer", sha[:9])
		}
	}
	return nil
}

func prepareLandWorktree(repoRoot, landDir, targetBranch string) error {
	_ = exec.Command("git", "-C", repoRoot, "fetch", "-q", "origin", targetBranch).Run()
	if _, err := os.Stat(filepath.Join(landDir, ".git")); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(landDir), 0o755); err != nil {
			return err
		}
		_ = exec.Command("git", "-C", repoRoot, "worktree", "prune").Run()
		cmd := exec.Command("git", "-C", repoRoot, "worktree", "add", "--detach", "-q", landDir, "origin/"+targetBranch)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
		}
	} else {
		_ = exec.Command("git", "-C", landDir, "cherry-pick", "--abort").Run()
		cmd := exec.Command("git", "-C", landDir, "reset", "-q", "--hard", "origin/"+targetBranch)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
		}
		_ = exec.Command("git", "-C", landDir, "clean", "-fdq").Run()
	}
	return nil
}

func applyEntryCommits(landDir, targetBranch string, e model.LandEntry) error {
	out, err := exec.Command("git", "-C", e.Worktree, "rev-list", "--reverse", "origin/"+targetBranch+".."+e.HeadSHA).Output()
	if err != nil {
		return err
	}
	commits := strings.Fields(string(out))
	for _, sha := range commits {
		cmd := exec.Command("git", "-C", landDir, "cherry-pick", "-S", sha)
		if co, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %s", sha[:9], strings.TrimSpace(string(co)))
		}
	}
	return nil
}

func parseMemMBSimple(s string, fallback int) int {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return fallback
	}
	mult := 1
	if strings.HasSuffix(s, "G") || strings.HasSuffix(s, "GB") {
		mult = 1024
		s = strings.TrimRight(s, "GB")
	} else if strings.HasSuffix(s, "M") || strings.HasSuffix(s, "MB") {
		s = strings.TrimRight(s, "MB")
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return fallback
	}
	return n * mult
}
