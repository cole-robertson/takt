// Package container finds the image a project's jobs run in, from the
// project's own files: takt.yml's image, a devcontainer, or a root Dockerfile.
package container

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"takt.now/takt/internal/model"
)

// AddImage tells an agent how to give a project an image, so its jobs run
// on every machine instead of only the one they were submitted from.
const AddImage = "Create .devcontainer/devcontainer.json and .devcontainer/Dockerfile with the project's build and test tools (see the takt skill), and Takt runs its jobs on every machine."

// Detect returns the container a job in repoRoot runs in, or nil when the
// project has no image of its own (the job then runs --here).
// image and dockerfile come from takt.yml and win over detection.
func Detect(repoRoot, image, dockerfile string) (*model.Container, error) {
	c, err := detect(repoRoot, image, dockerfile)
	if c != nil {
		slashPaths(c)
	}
	return c, err
}

// slashPaths writes c's paths with forward slashes, as every machine
// reads them: a job detected on Windows had .devcontainer\Dockerfile,
// which Docker in the Linux VM, or a Linux or Mac worker, can't open.
func slashPaths(c *model.Container) {
	slash := func(p string) string { return strings.ReplaceAll(p, `\`, "/") }
	c.Source, c.Dockerfile, c.Context = slash(c.Source), slash(c.Dockerfile), slash(c.Context)
	for i, f := range c.Compose {
		c.Compose[i] = slash(f)
	}
}

func detect(repoRoot, image, dockerfile string) (*model.Container, error) {
	if image != "" {
		return &model.Container{Source: "takt.yml", Image: image}, nil
	}
	if dockerfile != "" {
		rel, err := inside(repoRoot, dockerfile)
		if err != nil {
			return nil, err
		}
		if !isFile(filepath.Join(repoRoot, rel)) {
			return nil, fmt.Errorf("takt.yml dockerfile %s does not exist", dockerfile)
		}
		return &model.Container{Source: "takt.yml", Dockerfile: rel, Context: "."}, nil
	}
	if dc := findDevcontainer(repoRoot); dc != "" {
		return fromDevcontainer(repoRoot, dc)
	}
	for _, name := range []string{"Dockerfile", "Containerfile"} {
		if isFile(filepath.Join(repoRoot, name)) {
			return &model.Container{Source: name, Dockerfile: name, Context: "."}, nil
		}
	}
	return nil, nil
}

func findDevcontainer(repoRoot string) string {
	for _, rel := range []string{".devcontainer/devcontainer.json", ".devcontainer.json"} {
		if isFile(filepath.Join(repoRoot, rel)) {
			return rel
		}
	}
	// .devcontainer/<name>/devcontainer.json: only when there is exactly one.
	matches, _ := filepath.Glob(filepath.Join(repoRoot, ".devcontainer", "*", "devcontainer.json"))
	if len(matches) == 1 {
		rel, _ := filepath.Rel(repoRoot, matches[0])
		return rel
	}
	return ""
}

type devcontainerJSON struct {
	Image string `json:"image"`
	Build *struct {
		Dockerfile string            `json:"dockerfile"`
		Context    string            `json:"context"`
		Target     string            `json:"target"`
		Args       map[string]string `json:"args"`
	} `json:"build"`
	DockerFile        string            `json:"dockerFile"` // older spelling
	Context           string            `json:"context"`
	DockerComposeFile json.RawMessage   `json:"dockerComposeFile"`
	Service           string            `json:"service"`
	RunServices       []string          `json:"runServices"`
	ContainerEnv      map[string]string `json:"containerEnv"`
	RemoteEnv         map[string]string `json:"remoteEnv"`
	RunArgs           []string          `json:"runArgs"`
	RemoteUser        string            `json:"remoteUser"`
	ContainerUser     string            `json:"containerUser"`
	HostRequirements  struct {
		GPU json.RawMessage `json:"gpu"`
	} `json:"hostRequirements"`
}

func fromDevcontainer(repoRoot, rel string) (*model.Container, error) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, rel))
	if err != nil {
		return nil, err
	}
	var dc devcontainerJSON
	if err := json.Unmarshal(StripJSONC(raw), &dc); err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	dir := filepath.Dir(rel)
	c := &model.Container{Source: rel}
	resolve := func(p string) (string, error) { return inside(repoRoot, filepath.Join(dir, p)) }

	c.Env = map[string]string{}
	for k, v := range dc.ContainerEnv {
		c.Env[k] = v
	}
	for k, v := range dc.RemoteEnv {
		c.Env[k] = v
	}
	if len(c.Env) == 0 {
		c.Env = nil
	}
	c.User = dc.RemoteUser
	if c.User == "" {
		c.User = dc.ContainerUser
	}
	if g := strings.TrimSpace(string(dc.HostRequirements.GPU)); g == "true" || strings.Contains(g, "{") {
		c.GPU = true
	}
	for _, a := range dc.RunArgs {
		if a == "--gpus" || strings.HasPrefix(a, "--gpus=") {
			c.GPU = true
		}
	}

	if files := composeFiles(dc.DockerComposeFile); len(files) > 0 {
		if dc.Service == "" {
			return nil, fmt.Errorf("%s: dockerComposeFile needs a service", rel)
		}
		for _, f := range files {
			p, err := resolve(f)
			if err != nil {
				return nil, err
			}
			c.Compose = append(c.Compose, p)
		}
		c.Service = dc.Service
		c.RunServices = dc.RunServices
		return c, nil
	}
	if dc.Image != "" {
		c.Image = dc.Image
		return c, nil
	}
	dockerfile, ctx, target := dc.DockerFile, dc.Context, ""
	var args map[string]string
	if dc.Build != nil {
		if dc.Build.Dockerfile != "" {
			dockerfile = dc.Build.Dockerfile
		}
		if dc.Build.Context != "" {
			ctx = dc.Build.Context
		}
		target, args = dc.Build.Target, dc.Build.Args
	}
	if dockerfile == "" {
		return nil, fmt.Errorf("%s: no image, build.dockerfile or dockerComposeFile", rel)
	}
	if ctx == "" {
		ctx = "."
	}
	if c.Dockerfile, err = resolve(dockerfile); err != nil {
		return nil, err
	}
	if c.Context, err = resolve(ctx); err != nil {
		return nil, err
	}
	c.Target, c.BuildArgs = target, args
	return c, nil
}

func composeFiles(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(raw, &many)
	return many
}

// inside cleans a repo-relative path and refuses one that leaves the repo.
func inside(repoRoot, p string) (string, error) {
	clean := filepath.Clean(p)
	if filepath.IsAbs(clean) {
		// Through symlinks on both sides: git names a repository on macOS
		// under /private/var where the path says /var.
		root, abs := repoRoot, clean
		if r, err := filepath.EvalSymlinks(root); err == nil {
			root = r
		}
		if a, err := filepath.EvalSymlinks(abs); err == nil {
			abs = a
		}
		if rel, err := filepath.Rel(root, abs); err == nil {
			clean = rel
		}
	}
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("path %s is outside the repository", p)
	}
	return clean, nil
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// StripJSONC removes // and /* */ comments and trailing commas, which
// devcontainer.json allows, so encoding/json can read it.
func StripJSONC(in []byte) []byte {
	var out []byte
	inStr, esc := false, false
	for i := 0; i < len(in); i++ {
		ch := in[i]
		if inStr {
			out = append(out, ch)
			if esc {
				esc = false
			} else if ch == '\\' {
				esc = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			out = append(out, ch)
			continue
		}
		if ch == '/' && i+1 < len(in) && in[i+1] == '/' {
			for i < len(in) && in[i] != '\n' {
				i++
			}
			out = append(out, '\n')
			continue
		}
		if ch == '/' && i+1 < len(in) && in[i+1] == '*' {
			i += 2
			for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		if ch == ',' {
			j := i + 1
			for j < len(in) && (in[j] == ' ' || in[j] == '\t' || in[j] == '\n' || in[j] == '\r') {
				j++
			}
			if j < len(in) && (in[j] == '}' || in[j] == ']') {
				continue
			}
		}
		out = append(out, ch)
	}
	return out
}

// lockfiles are the dependency manifests whose content decides an image's
// contents, hashed with the Dockerfile so a changed lockfile rebuilds.
var lockfiles = []string{
	"Gemfile", "Gemfile.lock", "package.json", "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "bun.lockb", "bun.lock",
	"Cargo.toml", "Cargo.lock", "go.mod", "go.sum", "requirements.txt", "requirements-dev.txt", "poetry.lock", "uv.lock",
	"pyproject.toml", "Pipfile.lock", "mix.lock", "composer.lock", "Podfile.lock", "gradle.lockfile",
	".ruby-version", ".node-version", ".nvmrc", ".python-version", ".tool-versions", "mise.toml", ".mise.toml", "rust-toolchain.toml", "rust-toolchain",
}

// HashInputs lists the files whose content decides the image built from c:
// the Dockerfile, lockfiles at the context root, and the plain files the
// Dockerfile COPYs or ADDs. Paths are repo-relative and sorted.
func HashInputs(repoRoot string, c *model.Container) []string {
	if c == nil || c.Dockerfile == "" {
		return nil
	}
	seen := map[string]bool{c.Dockerfile: true}
	for _, name := range lockfiles {
		p := filepath.Join(c.Context, name)
		if isFile(filepath.Join(repoRoot, p)) {
			seen[filepath.Clean(p)] = true
		}
	}
	if raw, err := os.ReadFile(filepath.Join(repoRoot, c.Dockerfile)); err == nil {
		for _, src := range copySources(string(raw)) {
			p := filepath.Clean(filepath.Join(c.Context, src))
			if rel, err := inside(repoRoot, p); err == nil && isFile(filepath.Join(repoRoot, rel)) {
				seen[rel] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// copySources returns the local sources of COPY and ADD lines (not --from= ones).
func copySources(dockerfile string) []string {
	var out []string
	joined := strings.ReplaceAll(dockerfile, "\\\n", " ")
	for _, line := range strings.Split(joined, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 3 {
			continue
		}
		op := strings.ToUpper(f[0])
		if op != "COPY" && op != "ADD" {
			continue
		}
		var args []string
		fromStage := false
		for _, a := range f[1:] {
			if strings.HasPrefix(a, "--") {
				if strings.HasPrefix(a, "--from=") {
					fromStage = true
				}
				continue
			}
			args = append(args, a)
		}
		if fromStage || len(args) < 2 {
			continue
		}
		for _, src := range args[:len(args)-1] {
			if strings.ContainsAny(src, "*?[$") || strings.Contains(src, "://") || strings.HasPrefix(src, "[") {
				continue
			}
			out = append(out, src)
		}
	}
	return out
}
