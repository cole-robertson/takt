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
func (c *Coordinator) landOntoBranch(j model.Job, m model.Machine, peakMemMB int) {
	repoRoot := j.GitRepo
	if repoRoot == "" {
		repoRoot = j.WorkDir
	}
	commitSHA := j.ResultCommit
	if commitSHA == "" {
		commitSHA = j.GitCommit
	}
	landedSHA, exitCode, msg := c.GateAndLand(repoRoot, j.WorkDir, j.RepoID, j.OntoBranch, commitSHA, j.BaseSHA)
	if exitCode != 0 {
		c.finishJob(j.ID, model.StateFailed, exitCode, peakMemMB, msg, "", m)
		return
	}
	if latest, ok, _ := c.store.GetJob(j.ID); ok {
		latest.LandedSHA = landedSHA
		_ = c.store.SaveJob(latest)
	}
	c.finishJob(j.ID, model.StateDone, 0, peakMemMB, msg, "", m)
}

// GateAndLand is the single serialized landing gate for a repository branch.
// Both `--onto <branch>` and a future git receive-pack hook call this function:
// fetch origin/<branch>, merge/cherry-pick commits, fast-path push if unmoved or
// rerun [onto.<branch>].ci (with 1x flaky rerun on another machine), push and signoff.
func (c *Coordinator) GateAndLand(repoRoot, srcWorkDir, repoID, targetBranch, commitSHA, baseSHA string) (landedSHA string, exitCode int, message string) {
	c.landMu.Lock()
	defer c.landMu.Unlock()

	cfg, _, err := config.FindAndLoad(repoRoot)
	if err != nil || cfg == nil {
		return "", 1, "missing takt.toml for --onto " + targetBranch
	}
	ontoCfg := cfg.Onto[targetBranch]

	if repoID == "" {
		repoID = gitship.RepoID(repoRoot)
	}
	landDir := filepath.Join(gitship.WorkerCacheDir(), "land", repoID)
	if err := prepareLandWorktree(repoRoot, landDir, targetBranch); err != nil {
		return "", 1, "prepare land worktree: " + err.Error()
	}

	originBytes, err := exec.Command("git", "-C", landDir, "rev-parse", "origin/"+targetBranch).Output()
	if err != nil {
		return "", 1, "rev-parse origin/" + targetBranch + ": " + err.Error()
	}
	originSHA := strings.TrimSpace(string(originBytes))

	if err := applyCommitsOnto(landDir, srcWorkDir, targetBranch, commitSHA); err != nil {
		_ = exec.Command("git", "-C", landDir, "cherry-pick", "--abort").Run()
		return "", 2, "conflict"
	}

	headBytes, err := exec.Command("git", "-C", landDir, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", 1, "rev-parse HEAD: " + err.Error()
	}
	mergedSHA := strings.TrimSpace(string(headBytes))

	// If targetBranch moved since tests ran, rerun ONLY [onto.<branch>].ci on the merged commit.
	mainMoved := baseSHA == "" || originSHA != baseSHA
	if mainMoved && ontoCfg.CI != "" {
		passed, failedMachine, failSummary := c.runOntoCI(repoRoot, landDir, repoID, mergedSHA, cfg, ontoCfg.CI, "")
		if !passed && failedMachine != "" {
			rerunPassed, _, _ := c.runOntoCI(repoRoot, landDir, repoID, mergedSHA, cfg, ontoCfg.CI, failedMachine)
			if !rerunPassed {
				return "", 1, "failed: " + failSummary
			}
		} else if !passed {
			return "", 1, "failed: " + failSummary
		}
	}

	pushCmd := exec.Command("git", "-C", landDir, "push", "--no-verify", "origin", mergedSHA+":"+targetBranch)
	if out, err := pushCmd.CombinedOutput(); err != nil {
		return "", 1, "push failed: " + strings.TrimSpace(string(out))
	}
	if ontoCfg.Signoff {
		_ = exec.Command("gh", "signoff").Run()
	}
	return mergedSHA, 0, "landed " + mergedSHA[:9]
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
