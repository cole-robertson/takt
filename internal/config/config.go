package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config represents a repository's project-only takt.toml.
// Takt is a pure job runner: takt.toml declares requires, [prepare], and [secrets].
type Config struct {
	Image      string                  `toml:"image"`      // run jobs in this image instead of a detected one
	Dockerfile string                  `toml:"dockerfile"` // build jobs' image from this Dockerfile
	Requires   []string                `toml:"requires"`   // host mode only
	Prepare    PrepareConfig           `toml:"prepare"`    // host mode only
	Secrets    map[string]SecretSource `toml:"secrets"`
}

// PrepareConfig defines the one-time per-worker setup keyed by input file hashes.
type PrepareConfig struct {
	Command  string   `toml:"command"`
	Inputs   []string `toml:"inputs"`
	Requires []string `toml:"requires"` // Also accepted here and merged into top-level Requires.
}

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
	if undec := md.Undecoded(); len(undec) > 0 {
		keys := make([]string, len(undec))
		for i, k := range undec {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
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
	if len(cfg.Prepare.Requires) > 0 {
		seen := map[string]bool{}
		for _, r := range cfg.Requires {
			seen[r] = true
		}
		for _, r := range cfg.Prepare.Requires {
			if !seen[r] {
				seen[r] = true
				cfg.Requires = append(cfg.Requires, r)
			}
		}
	}
	return &cfg, nil
}

// HasHostSetup reports whether takt.toml prepares the host ([prepare] or requires).
func (c *Config) HasHostSetup() bool {
	return c != nil && (c.Prepare.Command != "" || len(c.Requires) > 0)
}

// PrepareInputsHash returns a deterministic SHA-256 hash of prepare.command + prepare.inputs contents.
func (c *Config) PrepareInputsHash(repoRoot string) (string, error) {
	h := sha256.New()
	h.Write([]byte("prepare:\n"))
	h.Write([]byte(c.Prepare.Command))
	h.Write([]byte("\n"))

	inputs := append([]string(nil), c.Prepare.Inputs...)
	sort.Strings(inputs)
	for _, rel := range inputs {
		clean := filepath.Clean(rel)
		if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
			return "", fmt.Errorf("prepare.inputs path must be inside repo: %s", rel)
		}
		h.Write([]byte("file:" + clean + "\n"))
		data, err := os.ReadFile(filepath.Join(repoRoot, clean))
		if err != nil {
			if os.IsNotExist(err) {
				h.Write([]byte("<missing>\n"))
				continue
			}
			return "", err
		}
		h.Write(data)
		h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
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
