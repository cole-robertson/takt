package coord

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/secrets"
)

// hostFeatures are needs only a host can meet, so jobs asking for them never
// run in a container: macOS and Xcode, Windows, and this machine's own services.
var hostFeatures = map[string]bool{
	"local": true, "darwin": true, "macos": true, "xcode": true, "ios-simulator": true, "windows": true,
}

// RunsOnHost reports whether a job's needs keep it out of containers.
func RunsOnHost(features []string) bool {
	for _, f := range features {
		if hostFeatures[f] {
			return true
		}
	}
	return false
}

// ShipProject snapshots the git repository around j.WorkDir so any worker
// can run it, and picks how it runs: in the project's own container (its
// Dockerfile, devcontainer or takt.toml image) by default, on the host when
// host is set, the job needs a host feature, or the project has no image.
// Secrets are sealed to each machine's key; sealed is nil when there are none.
// It does nothing for a directory outside git.
func ShipProject(stateDir string, machines []model.Machine, j *model.Job, host bool) (sealed map[string]string, err error) {
	if j.WorkDir == "" {
		return nil, nil
	}
	repoRoot, rerr := gitship.RepoRoot(j.WorkDir)
	cfg, cfgRoot, cfgErr := config.FindAndLoad(j.WorkDir)
	if cfgErr != nil {
		fmt.Fprintf(os.Stderr, "takt: warning: failed to parse takt.toml: %v\n", cfgErr)
		cfg = nil
	}
	if (rerr != nil || repoRoot == "") && cfgRoot != "" {
		repoRoot = cfgRoot
	}
	if repoRoot == "" {
		return nil, nil
	}
	snapSHA, err := gitship.SnapshotCommit(repoRoot)
	if err != nil {
		return nil, nil
	}
	if stateDir == "" {
		stateDir = DefaultStateDir()
	}
	repoID := gitship.RepoID(repoRoot)
	bareRepo := filepath.Join(stateDir, "repos", repoID+".git")
	snapRef := fmt.Sprintf("refs/takt/snap-%d", time.Now().UnixNano())
	if err := gitship.PushSnapshot(repoRoot, bareRepo, snapRef, snapSHA); err != nil {
		return nil, fmt.Errorf("ship git snapshot: %w", err)
	}
	j.GitRepo = repoRoot
	j.RepoID = repoID
	j.SnapshotRef = snapRef
	j.ResultRef = snapRef + "-result"
	j.GitCommit = snapSHA
	// The default branch goes along, so checkouts have origin/main for tools
	// that compare against it (undercover, changed-files lint).
	if branch, baseSHA := gitship.DefaultBranch(repoRoot); branch != "" {
		if err := gitship.PushSnapshot(repoRoot, bareRepo, snapRef+"-base", baseSHA); err == nil {
			j.BaseRef, j.BaseBranch = snapRef+"-base", branch
		}
	}
	if rel, relErr := filepath.Rel(repoRoot, j.WorkDir); relErr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		j.WorkSubdir = rel
	}

	if !host && !RunsOnHost(j.Needs.Features) {
		image, dockerfile := "", ""
		if cfg != nil {
			image, dockerfile = cfg.Image, cfg.Dockerfile
		}
		spec, derr := container.Detect(repoRoot, image, dockerfile)
		if derr != nil {
			return nil, derr
		}
		if spec != nil {
			// [prepare] runs inside the image before the job; requires only
			// ever described a host, and an image brings its own tools.
			if cfg != nil {
				if j.PrepareCmd == "" {
					j.PrepareCmd = cfg.Prepare.Command
				}
				if len(cfg.Requires) > 0 {
					fmt.Fprintf(os.Stderr, "takt: %s runs in its %s, so takt.toml's requires is ignored\n", filepath.Base(repoRoot), spec.Source)
				}
			}
			if j.Needs.GPUMemMB > 0 || hasAny(j.Needs.Features, "gpu", "cuda", "nvenc") {
				spec.GPU = true
			}
			spec.Project = gitship.ProjectKey(repoRoot)
			container.MeasureSidecars(repoRoot, spec)
			j.Container = spec
		}
	}
	if j.Container == nil {
		// Host mode: the machine must already have the project's tools.
		if cfg != nil {
			if j.PrepareCmd == "" {
				j.PrepareCmd = cfg.Prepare.Command
				j.EnvHash, _ = cfg.PrepareInputsHash(repoRoot)
			}
			j.Needs.RequiredTools = appendNew(j.Needs.RequiredTools, cfg.Requires...)
		}
		j.Needs.RequiredTools = appendNew(j.Needs.RequiredTools, DetectToolsFromCommand(j.Command)...)
	}

	if cfg == nil {
		return nil, nil
	}
	plain, serr := cfg.ResolveSecrets(repoRoot)
	if serr != nil || len(plain) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(plain))
	for k := range plain {
		names = append(names, k)
	}
	sort.Strings(names)
	j.SecretNames = names
	sealed = map[string]string{}
	for _, m := range machines {
		if m.PubKey != "" {
			if ct, err := secrets.Seal(m.PubKey, plain); err == nil && ct != "" {
				sealed[m.Name] = ct
			}
		}
	}
	return sealed, nil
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

func appendNew(list []string, add ...string) []string {
	for _, a := range add {
		if a != "" && !hasAny(list, a) {
			list = append(list, a)
		}
	}
	return list
}

// DetectToolsFromCommand names the host tools a command plainly needs, so a
// host-mode job only goes to machines that have them.
func DetectToolsFromCommand(cmd string) []string {
	tokens := strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == ';' || r == '&' || r == '|' || r == '\'' || r == '"' || r == '(' || r == ')'
	})
	toolMap := map[string]string{
		"cargo": "cargo", "rustc": "cargo", "nix": "nix", "nix-build": "nix", "nix-shell": "nix",
		"go": "go", "node": "node", "npm": "node", "npx": "node", "pnpm": "node", "bun": "node",
		"ruby": "ruby", "bundle": "ruby", "rails": "ruby", "python3": "python3", "pytest": "python3",
		"uv": "uv", "gradle": "gradle", "xcodebuild": "xcodebuild",
	}
	var out []string
	for _, tok := range tokens {
		if tool, ok := toolMap[filepath.Base(tok)]; ok {
			out = appendNew(out, tool)
		}
	}
	return out
}
