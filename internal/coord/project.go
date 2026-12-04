package coord

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/secrets"
	"takt.now/takt/internal/worker"
)

// macFeatures are needs only a macOS VM meets: jobs asking for them run in
// a fresh macOS VM, never in the project's container.
var macFeatures = map[string]bool{"darwin": true, "macos": true, "xcode": true, "ios-simulator": true, "metal": true}

// RunsInMacVM reports whether a job's needs send it to a macOS VM.
func RunsInMacVM(features []string) bool {
	for _, f := range features {
		if macFeatures[f] {
			return true
		}
	}
	return false
}

// RunsInWindowsVM reports whether a job's needs send it to Windows: a fresh
// VM, or a Windows machine for windows-native.
func RunsInWindowsVM(features []string) bool {
	return hasAny(features, "windows", "windows-vm", "windows-native")
}

// ShipProject snapshots the git repository around j.WorkDir so any worker
// can run it: in the project's own container (its Dockerfile, devcontainer
// or takt.yml image), or in a fresh macOS or Windows VM for jobs that need
// one. A job with nothing to run in (no git repository, or a project with
// no image) runs --here instead, and Takt says so on stderr; a Windows job
// can't, so it fails instead.
// Secrets are sealed to each machine's key; sealed is nil when there are none.
// The snapshot goes to the coordinator through cl: a push on its own
// machine, a bundle over HTTPS from any other.
func ShipProject(ctx context.Context, cl *Client, machines []model.Machine, j *model.Job) (sealed map[string]string, err error) {
	if j.WorkDir == "" {
		return nil, nil
	}
	windows := RunsInWindowsVM(j.Needs.Features) && !j.Here
	repoRoot, rerr := gitship.RepoRoot(j.WorkDir)
	cfg, cfgRoot, cfgErr := config.FindAndLoad(j.WorkDir)
	if cfgErr != nil {
		note(ctx, "warning: ignoring the project's config: %v", cfgErr)
		cfg = nil
	}
	if cfg != nil {
		for _, w := range cfg.Warnings {
			note(ctx, "%s", w)
		}
	}
	if (rerr != nil || repoRoot == "") && cfgRoot != "" {
		repoRoot = cfgRoot
	}
	missing, install := false, ""
	if repoRoot == "" {
		missing, install = gitship.GitMissing()
	}
	if repoRoot == "" && windows {
		if missing {
			return nil, fmt.Errorf("a Windows job copies its git checkout into the VM, and git isn't installed on this machine: %s, then git init in %s", install, j.WorkDir)
		}
		return nil, fmt.Errorf("a Windows job copies its git checkout into the VM, and %s is not in a git repository (git init there)", j.WorkDir)
	}
	if repoRoot == "" && !windows && notAProject(j.WorkDir) {
		// A first try (takt run -- echo hello) from the home folder: a
		// project's advice (git init, an image) would be bad advice here.
		j.Here = true
		if dir, ok := windowsServiceHere(); ok {
			// Takt's service account can't act as the person in their
			// folder: it runs in one of Takt's own.
			note(ctx, "%s isn't in a project, so this job runs here, on %s, in a folder of Takt's own (%s): Takt runs on this Windows machine as its own account, not as you. Run takt inside a git project to use its files and your other machines too.", j.WorkDir, thisMachine(), dir)
			j.WorkDir = dir
			return nil, nil
		}
		note(ctx, "%s isn't in a project, so this job runs here, on %s. Run takt inside a project to use your other machines too.", j.WorkDir, thisMachine())
		return nil, nil
	}
	if repoRoot == "" && missing {
		return nil, runHere(ctx, j, "git isn't installed on this machine", "To ship jobs to your other machines, "+install+", then git init in "+j.WorkDir+". "+container.AddImage)
	}
	if repoRoot == "" {
		return nil, runHere(ctx, j, j.WorkDir+" is not in a git repository", "Run git init there. "+container.AddImage)
	}

	var spec *model.Container
	if !RunsInMacVM(j.Needs.Features) && !windows {
		image, dockerfile := "", ""
		if cfg != nil {
			image, dockerfile = cfg.Image, cfg.Dockerfile
		}
		if spec, err = container.Detect(repoRoot, image, dockerfile); err != nil {
			return nil, err
		}
		if spec == nil {
			j.NoImage = true
			if err := runHere(ctx, j, filepath.Base(repoRoot)+" has no image (no .devcontainer, Dockerfile or takt.yml image)", container.AddImage); err != nil {
				return nil, err
			}
			return sealSecrets(ctx, cfg, repoRoot, machines, j), nil
		}
	}

	shallow := gitship.Shallow(repoRoot)
	if shallow {
		note(ctx, "%s is a shallow clone, so the job gets its working tree without the git history (git fetch --unshallow there ships the history too)", filepath.Base(repoRoot))
	}
	snapSHA, err := gitship.SnapshotCommit(repoRoot)
	if err != nil && windows {
		return nil, fmt.Errorf("snapshot %s for its Windows VM: %w", filepath.Base(repoRoot), err)
	}
	if err != nil {
		if err := runHere(ctx, j, "Takt couldn't snapshot "+filepath.Base(repoRoot)+" ("+err.Error()+")", ""); err != nil {
			return nil, err
		}
		return sealSecrets(ctx, cfg, repoRoot, machines, j), nil
	}
	repoID := gitship.RepoID(repoRoot)
	snapRef := fmt.Sprintf("refs/takt/snap-%d", time.Now().UnixNano())
	if err := cl.PushSnapshot(ctx, repoRoot, repoID, snapRef, snapSHA); err != nil {
		return nil, fmt.Errorf("ship git snapshot: %w", err)
	}
	j.RepoID = repoID
	j.SnapshotRef = snapRef
	j.GitCommit = snapSHA
	// The default branch goes along, so checkouts have origin/main for tools
	// that compare against it (undercover, changed-files lint).
	// A shallow clone's default branch has no history to ship either.
	if branch, baseSHA := gitship.DefaultBranch(repoRoot); branch != "" && !shallow {
		if err := cl.PushSnapshot(ctx, repoRoot, repoID, snapRef+"-base", baseSHA); err == nil {
			j.BaseRef, j.BaseBranch = snapRef+"-base", branch
		}
	}
	if rel, relErr := filepath.Rel(repoRoot, j.WorkDir); relErr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		j.WorkSubdir = rel
	}
	var withDirs []string
	if cfg != nil {
		withDirs = cfg.With
	}
	if err := shipWith(ctx, cl, repoRoot, snapRef, append(slices.Clone(withDirs), j.WithDirs...), j); err != nil {
		return nil, err
	}

	if spec != nil {
		// spec.GPU means Docker's NVIDIA runtime (--gpus all): cuda and
		// nvenc, or a bare --gpu-mem that names no capability. The other
		// capabilities get their devices on the worker. A devcontainer's
		// hostRequirements.gpu means cuda, so the job asks for it.
		asksGPU := false
		for _, f := range j.Needs.Features {
			asksGPU = asksGPU || model.IsGPUCapability(model.GPUCapability(f))
		}
		if hasAny(j.Needs.Features, "gpu", "cuda", "nvenc") || (j.Needs.GPUMemMB > 0 && !asksGPU) {
			spec.GPU = true
		}
		if spec.GPU && !hasAny(j.Needs.Features, "gpu", "cuda", "nvenc") {
			j.Needs.Features = append(j.Needs.Features, "cuda")
		}
		spec.Project = gitship.ProjectKey(repoRoot)
		container.MeasureSidecars(repoRoot, spec)
		spec.ImageHash = container.ImageHash(repoRoot, spec)
		j.Container = spec
	}
	// [prepare] runs before the job, in its container or macOS VM. It is
	// a POSIX shell command, which a Windows VM's cmd.exe wouldn't run.
	if cfg != nil && j.PrepareCmd == "" && !windows {
		j.PrepareCmd = cfg.Prepare.Command
	}
	// takt.yml's windows: is what the project's Windows jobs need: they run
	// in a VM from the project's own image, which has it.
	if cfg != nil && windows && cfg.Windows.Declared() {
		j.WindowsSetup = cfg.Windows.Setup
		j.WindowsEnv = nil
		for k, v := range cfg.Windows.Env {
			j.WindowsEnv = append(j.WindowsEnv, k+"="+v)
		}
		sort.Strings(j.WindowsEnv)
	}
	return sealSecrets(ctx, cfg, repoRoot, machines, j), nil
}

// shipWith snapshots each repository in dirs (takt.yml's with: and takt
// run --with; relative ones are from j.WorkDir) exactly as it ships the
// job's own, uncommitted and untracked files included, and ships it beside
// it in its repository's mirror, under a ref of its own next to snapRef. It records them on j, with where
// each sits under the job's root (gitship.Layout): there the worker checks
// each one out.
func shipWith(ctx context.Context, cl *Client, repoRoot, snapRef string, dirs []string, j *model.Job) error {
	if len(dirs) == 0 {
		return nil
	}
	var roots []string
	seen := map[string]bool{}
	for _, d := range dirs {
		if !filepath.IsAbs(d) {
			d = filepath.Join(j.WorkDir, d)
		}
		d = filepath.Clean(d)
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			return fmt.Errorf("--with %s: no such folder", d)
		}
		root, err := gitship.RepoRoot(d)
		if err != nil || root == "" {
			if missing, install := gitship.GitMissing(); missing {
				return fmt.Errorf("--with %s: git isn't installed on this machine, and Takt ships a repository's snapshot: %s, then git init there", d, install)
			}
			return fmt.Errorf("--with %s is not in a git repository; Takt ships a repository's snapshot, so run git init there", d)
		}
		if root = filepath.Clean(root); !seen[root] {
			seen[root] = true
			roots = append(roots, root)
		}
	}
	repoPath, places, err := gitship.Layout(repoRoot, roots)
	if err != nil {
		return err
	}
	j.WithDirs, j.With = roots, nil
	for i, root := range roots {
		sha, err := gitship.SnapshotCommit(root)
		if err != nil {
			return fmt.Errorf("snapshot --with %s: %w", root, err)
		}
		// Each gets a ref of its own: another worktree of the job's own
		// repository (or of another --with) shares its RepoID, so its
		// mirror, and under one ref the last snapshot pushed would be
		// every checkout's.
		id, ref := gitship.RepoID(root), fmt.Sprintf("%s-with-%d", snapRef, i+1)
		if err := cl.PushSnapshot(ctx, root, id, ref, sha); err != nil {
			return fmt.Errorf("ship --with %s: %w", root, err)
		}
		j.With = append(j.With, model.WithRepo{Dir: root, Path: places[i], RepoID: id, SnapshotRef: ref, Commit: sha})
	}
	j.RepoPath = repoPath
	return nil
}

// runHere makes j a --here job, saying why: Takt has nothing else to run it
// in. The agent reads this, so it says what that costs and how to fix it.
// On a Windows machine where Takt runs as a service of its own account,
// which can't act as the person in their folder, it refuses the job
// instead: a job sent there would only fail.
func runHere(ctx context.Context, j *model.Job, why, fix string) error {
	if fix != "" {
		fix = " " + fix
	}
	if _, ok := windowsServiceHere(); ok {
		return fmt.Errorf("%s, and Takt can't run it in your folder as it is here: on this Windows machine Takt runs as its own account, not as you.%s", why, fix)
	}
	j.Here = true
	note(ctx, "%s, so this job runs --here: only on %s, in this checkout as it is, and your other machines can't help.%s", why, thisMachine(), fix)
	return nil
}

// windowsServiceHere is worker.WindowsServiceHere; tests replace it.
var windowsServiceHere = worker.WindowsServiceHere

// ProjectOf is the project a job from dir names (gitship.ProjectName),
// and "" for a folder in no project: a home folder or one above it,
// outside git. The installer's first job, from the home folder, showed
// the person's name as its project.
func ProjectOf(dir string) string {
	if dir == "" {
		return ""
	}
	if notAProject(dir) {
		if root, err := gitship.RepoRoot(dir); err != nil || root == "" {
			return ""
		}
	}
	return gitship.ProjectName(dir)
}

// notAProject says whether dir is a folder no project lives in: the home
// folder, one above it, or the file system's root.
func notAProject(dir string) bool {
	dir = filepath.Clean(dir)
	if dir == filepath.Dir(dir) { // the root (or a Windows drive's)
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	home = filepath.Clean(home)
	return dir == home || strings.HasPrefix(home, dir+string(filepath.Separator))
}

// thisMachine names the machine a --here job submitted from here runs on.
func thisMachine() string {
	if cfg, ok, _ := worker.JoinedConfig(); ok && cfg.Name != "" {
		return cfg.Name
	}
	return worker.DefaultMachineName()
}

// sealSecrets resolves the secrets the project's config gives j (its own
// and, for a takt.yml job, the job's) and seals them to each machine's key,
// naming them on j; nil when there are none.
func sealSecrets(ctx context.Context, cfg *config.Config, repoRoot string, machines []model.Machine, j *model.Job) map[string]string {
	if cfg == nil {
		return nil
	}
	plain, serr := config.ResolveSecrets(repoRoot, cfg.SecretsFor(j.NamedJob))
	if serr != nil {
		note(ctx, "warning: the job runs without its secrets: %v", serr)
		return nil
	}
	if len(plain) == 0 {
		return nil
	}
	names := make([]string, 0, len(plain))
	for k := range plain {
		names = append(names, k)
	}
	sort.Strings(names)
	j.SecretNames = names
	sealed := map[string]string{}
	for _, m := range machines {
		if m.PubKey != "" {
			if ct, err := secrets.Seal(m.PubKey, plain); err == nil && ct != "" {
				sealed[m.Name] = ct
			}
		}
	}
	return sealed
}

func hasAny(list []string, want ...string) bool {
	for _, have := range list {
		for _, w := range want {
			if have == w {
				return true
			}
		}
	}
	return false
}
