package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config represents a repository's project-only takt.toml.
type Config struct {
	Prepare       string                  `toml:"prepare"`
	PrepareInputs []string                `toml:"prepare_inputs"`
	Services      []string                `toml:"services"`
	Secrets       map[string]SecretSource `toml:"secrets"`
	Land          LandConfig              `toml:"land"`
	CI            CIConfig                `toml:"ci"`
}

// SecretSource defines where a Takt env-var secret is read at submit time.
type SecretSource struct {
	FromEnv  string `toml:"from_env"`
	FromFile string `toml:"from_file"`
}

// LandConfig configures `takt land` for the repository.
type LandConfig struct {
	Branch        string `toml:"branch"`
	Signoff       bool   `toml:"signoff"`
	CommitSigners string `toml:"commit_signers"`
}

// CIConfig holds the CI halves run by `takt land`.
type CIConfig struct {
	Halves []CIHalf `toml:"halves"`
}

// CIHalf is one parallel CI leg declared in takt.toml.
type CIHalf struct {
	Name     string   `toml:"name"`
	Command  string   `toml:"command"`
	Cores    int      `toml:"cores"`
	Mem      string   `toml:"mem"`
	Services []string `toml:"services"`
	Features []string `toml:"features"`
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
			// Reached repo root with no takt.toml.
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
	if cfg.Land.Branch == "" {
		cfg.Land.Branch = "main"
	}
	for name, src := range cfg.Secrets {
		if src.FromEnv == "" && src.FromFile == "" {
			// Shorthand: empty table defaults to reading env var of the same name.
			src.FromEnv = name
			cfg.Secrets[name] = src
		}
		if src.FromEnv != "" && src.FromFile != "" {
			return nil, fmt.Errorf("%s: secret %q cannot set both from_env and from_file", path, name)
		}
	}
	return &cfg, nil
}

// PrepareInputsHash returns a deterministic SHA-256 hash of prepare + prepare_inputs contents.
func (c *Config) PrepareInputsHash(repoRoot string) (string, error) {
	h := sha256.New()
	h.Write([]byte("prepare:\n"))
	h.Write([]byte(c.Prepare))
	h.Write([]byte("\n"))

	inputs := append([]string(nil), c.PrepareInputs...)
	sort.Strings(inputs)
	for _, rel := range inputs {
		clean := filepath.Clean(rel)
		if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
			return "", fmt.Errorf("prepare_inputs path must be inside repo: %s", rel)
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
