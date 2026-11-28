package coord

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// landOntoBranch handles automatic landing for a passing job submitted with --onto <branch>.
// One landing per project runs at a time, serialized by c.landMu.
func (c *Coordinator) landOntoBranch(j model.Job, m model.Machine, peakMemMB int) {
	c.landMu.Lock()
	defer c.landMu.Unlock()

	targetBranch := j.OntoBranch
	repoRoot := j.GitRepo
	if repoRoot == "" {
		repoRoot = j.WorkDir
	}
	cfg, _, err := config.FindAndLoad(repoRoot)
	if err != nil || cfg == nil {
		c.finishJob(j.ID, model.StateFailed, 1, peakMemMB, "missing takt.toml for --onto "+targetBranch, "", m)
		return
	}
	ontoCfg := cfg.Onto[targetBranch]

	repoID := j.RepoID
	if repoID == "" {
		repoID = gitship.RepoID(repoRoot)
	}
	landDir := filepath.Join(gitship.WorkerCacheDir(), "land", repoID)
	if err := prepareLandWorktree(repoRoot, landDir, targetBranch); err != nil {
		c.finishJob(j.ID, model.StateFailed, 1, peakMemMB, "prepare land worktree: "+err.Error(), "", m)
		return
	}

	// Check current origin/<targetBranch> SHA after fetching GitHub.
	originBytes, err := exec.Command("git", "-C", landDir, "rev-parse", "origin/"+targetBranch).Output()
	if err != nil {
		c.finishJob(j.ID, model.StateFailed, 1, peakMemMB, "rev-parse origin/"+targetBranch+": "+err.Error(), "", m)
		return
	}
	originSHA := strings.TrimSpace(string(originBytes))

	// Apply the job's commits onto origin/<targetBranch>.
	commitSHA := j.ResultCommit
	if commitSHA == "" {
		commitSHA = j.GitCommit
	}
	if err := applyCommitsOnto(landDir, j.WorkDir, targetBranch, commitSHA); err != nil {
		_ = exec.Command("git", "-C", landDir, "cherry-pick", "--abort").Run()
		c.finishJob(j.ID, model.StateFailed, 2, peakMemMB, "conflict", "", m)
		return
	}

	headBytes, err := exec.Command("git", "-C", landDir, "rev-parse", "HEAD").Output()
	if err != nil {
		c.finishJob(j.ID, model.StateFailed, 1, peakMemMB, "rev-parse HEAD: "+err.Error(), "", m)
		return
	}
	mergedSHA := strings.TrimSpace(string(headBytes))

	// If main moved since the job's tests ran, rerun ONLY [onto.<branch>].ci on the merged commit.
	mainMoved := j.BaseSHA == "" || originSHA != j.BaseSHA
	if mainMoved && ontoCfg.CI != "" {
		passed, failedMachine, failSummary := c.runOntoCI(repoRoot, landDir, repoID, mergedSHA, cfg, ontoCfg.CI, "")
		if !passed && failedMachine != "" {
			// Flaky test policy: rerun once on a different machine; if it passes, record as flaky and land.
			rerunPassed, _, _ := c.runOntoCI(repoRoot, landDir, repoID, mergedSHA, cfg, ontoCfg.CI, failedMachine)
			if !rerunPassed {
				c.finishJob(j.ID, model.StateFailed, 1, peakMemMB, "failed: "+failSummary, "", m)
				return
			}
		} else if !passed {
			c.finishJob(j.ID, model.StateFailed, 1, peakMemMB, "failed: "+failSummary, "", m)
			return
		}
	}

	// Push green merged commit to origin/<targetBranch> and record signoff.
	pushCmd := exec.Command("git", "-C", landDir, "push", "--no-verify", "origin", mergedSHA+":"+targetBranch)
	if out, err := pushCmd.CombinedOutput(); err != nil {
		c.finishJob(j.ID, model.StateFailed, 1, peakMemMB, "push failed: "+strings.TrimSpace(string(out)), "", m)
		return
	}
	if ontoCfg.Signoff {
		_ = exec.Command("gh", "signoff").Run()
	}

	if latest, ok, _ := c.store.GetJob(j.ID); ok {
		latest.LandedSHA = mergedSHA
		_ = c.store.SaveJob(latest)
	}
	c.finishJob(j.ID, model.StateDone, 0, peakMemMB, "landed "+mergedSHA[:9], "", m)
}

func (c *Coordinator) runOntoCI(repoRoot, landDir, repoID, mergedSHA string, cfg *config.Config, ciCmd, excludeMachine string) (bool, string, string) {
	bareRepo := filepath.Join(c.stateDir, "repos", repoID+".git")
	snapRef := "refs/takt/onto-" + mergedSHA[:12]
	if err := gitship.PushSnapshot(landDir, bareRepo, snapRef, mergedSHA); err != nil {
		return false, "", "push snapshot: " + err.Error()
	}
	envHash, _ := cfg.PrepareInputsHash(landDir)
	sealedByMachine := c.sealProjectSecrets(repoRoot, cfg)
	var tried []string
	if excludeMachine != "" {
		tried = []string{excludeMachine}
	}
	j := model.Job{
		Command:       ciCmd,
		WorkDir:       landDir,
		RepoID:        repoID,
		SnapshotRef:   snapRef,
		GitCommit:     mergedSHA,
		PrepareCmd:    cfg.Prepare.Command,
		EnvHash:       envHash,
		Kind:          repoID + "-onto-ci",
		Priority:      model.PriorityShip,
		NoCache:       true,
		TriedMachines: tried,
		SealedSecrets: sealedByMachine,
		Needs: model.Needs{
			Cores:    8,
			MemMB:    14336,
			Features: cfg.ServiceNames(),
		},
	}
	out, err := c.Submit(j)
	if err != nil {
		return false, "", err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, out.ID)
	if err != nil || done.State != model.StateDone || done.ExitCode != 0 {
		return false, done.Machine, fmt.Sprintf("ci on %s (exit %d)", done.Machine, done.ExitCode)
	}
	return true, "", ""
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

func applyCommitsOnto(landDir, srcWorkDir, targetBranch, commitSHA string) error {
	out, err := exec.Command("git", "-C", srcWorkDir, "rev-list", "--reverse", "origin/"+targetBranch+".."+commitSHA).Output()
	if err != nil {
		return err
	}
	commits := strings.Fields(string(out))
	if len(commits) == 0 {
		return fmt.Errorf("no commits ahead of origin/%s", targetBranch)
	}
	for _, sha := range commits {
		cmd := exec.Command("git", "-C", landDir, "cherry-pick", "-S", sha)
		if co, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %s", sha[:9], strings.TrimSpace(string(co)))
		}
	}
	return nil
}
