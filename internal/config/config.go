package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config represents a repository's project-only takt.toml: the image jobs
// run in, a [prepare] command, and [secrets].
type Config struct {
	Image      string                  `toml:"image"`      // run jobs in this image instead of a detected one
	Dockerfile string                  `toml:"dockerfile"` // build jobs' image from this Dockerfile
	Prepare    PrepareConfig           `toml:"prepare"`    // runs before each job, in its container or macOS VM
	Secrets    map[string]SecretSource `toml:"secrets"`

	// Unknown lists keys Takt doesn't read, so the submitter can say so.
	// Keys that only ever described host jobs (requires, [prepare] inputs)
	// are left out of it: they are ignored without a word.
	Unknown []string `toml:"-"`
}

// PrepareConfig is a command that runs before each job, where the job runs.
type PrepareConfig struct {
	Command string `toml:"command"`
}

// retiredKeys described host jobs, which Takt no longer runs; takt.toml
// files that still set them keep working.
var retiredKeys = map[string]bool{"requires": true, "prepare.inputs": true, "prepare.requires": true}

// SecretSource defines where a Takt env-var secret is read at submit time.
type SecretSource struct {
	FromEnv  string `toml:"from_env"`
	FromFile string `toml:"from_file"`
}

// FindAndLoad walks up from dir looking for takt.toml.
// Returns (nil, "", nil) if no takt.toml exists in dir or any ancestor up to .git.
func FindAndLoad(dir string) (*Config, string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", err
	}
	cur := abs
	for {
		cand := filepath.Join(cur, "takt.toml")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			cfg, err := Load(cand)
			if err != nil {
				return nil, cur, err
			}
			return cfg, cur, nil
		}
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return nil, cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil, "", nil
		}
		cur = parent
	}
}

// Load parses a takt.toml file and validates its schema.
func Load(path string) (*Config, error) {
	var cfg Config
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	undecoded := md.Undecoded()
	for _, k := range undecoded {
		key := k.String()
		if retiredKeys[key] {
			continue
		}
		table := false // [services] is named by its keys (services.postgres)
		for _, other := range undecoded {
			if strings.HasPrefix(other.String(), key+".") {
				table = true
				break
			}
		}
		if !table {
			cfg.Unknown = append(cfg.Unknown, key)
		}
	}
	if cfg.Image != "" && cfg.Dockerfile != "" {
		return nil, fmt.Errorf("%s: set image or dockerfile, not both", path)
	}
	for name, src := range cfg.Secrets {
		if src.FromEnv == "" && src.FromFile == "" {
			src.FromEnv = name
			cfg.Secrets[name] = src
		}
		if src.FromEnv != "" && src.FromFile != "" {
			return nil, fmt.Errorf("%s: secret %q cannot set both from_env and from_file", path, name)
		}
	}
	return &cfg, nil
}

// ResolveSecrets reads the declared env-var secrets on the submitter machine.
func (c *Config) ResolveSecrets(repoRoot string) (map[string]string, error) {
	if len(c.Secrets) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(c.Secrets))
	for name, src := range c.Secrets {
		if src.FromFile != "" {
			clean := filepath.Clean(src.FromFile)
			if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
				return nil, fmt.Errorf("secret %q from_file must stay inside repo: %s", name, src.FromFile)
			}
			data, err := os.ReadFile(filepath.Join(repoRoot, clean))
			if err != nil && os.IsNotExist(err) {
				if mainRoot := mainWorktreeRoot(repoRoot); mainRoot != "" && mainRoot != repoRoot {
					data, err = os.ReadFile(filepath.Join(mainRoot, clean))
				}
			}
			if err != nil {
				return nil, fmt.Errorf("read secret %q from %s: %w", name, clean, err)
			}
			out[name] = strings.TrimSpace(string(data))
		} else {
			envKey := src.FromEnv
			if envKey == "" {
				envKey = name
			}
			val, ok := os.LookupEnv(envKey)
			if !ok {
				return nil, fmt.Errorf("secret %q: environment variable %s is not set", name, envKey)
			}
			out[name] = val
		}
	}
	return out, nil
}

// mainWorktreeRoot returns the main repository root when repoRoot is a linked git worktree,
// so gitignored secret files (like config/master.key) in the main checkout are still found.
func mainWorktreeRoot(repoRoot string) string {
	out, err := exec.Command("git", "-C", repoRoot, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	common := strings.TrimSpace(string(out))
	if common == "" {
		return ""
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(repoRoot, common)
	}
	common = filepath.Clean(common)
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	return ""
}
