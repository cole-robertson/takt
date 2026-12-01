package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is a project's Takt config, from takt.yml, takt.toml, or both:
// the image jobs run in, a prepare command, secrets, and (takt.yml only)
// named jobs. Every key is optional; most projects have no config at all.
type Config struct {
	Image      string                  `toml:"image"`      // run jobs in this image instead of a detected one
	Dockerfile string                  `toml:"dockerfile"` // build jobs' image from this Dockerfile
	Prepare    PrepareConfig           `toml:"prepare"`    // runs before each job, in its container or macOS VM
	Secrets    map[string]SecretSource `toml:"secrets"`

	// Jobs are takt.yml's named jobs, run with `takt run <name>`.
	Jobs map[string]Job `toml:"-"`

	// Windows is what the project's Windows jobs need (takt.yml only).
	Windows WindowsConfig `toml:"-"`

	// Files names the config files read, takt.yml first.
	Files []string `toml:"-"`

	// Unknown lists keys Takt doesn't read, so the submitter can say so.
	// Keys that only ever described host jobs (requires, [prepare] inputs)
	// are left out of it: they are ignored without a word.
	Unknown []string `toml:"-"`

	// Warnings are one-line notes for the submitter (keys Takt doesn't
	// read), never errors.
	Warnings []string `toml:"-"`
}

// PrepareConfig is a command that runs before each job, where the job runs.
type PrepareConfig struct {
	Command string `toml:"command"`
}

// WindowsConfig is takt.yml's windows: what the project's Windows jobs
// need. Setup is a PowerShell script Takt runs once in a fresh Windows VM
// to make the project's Windows image; Env are variables every job in that
// image gets (and the setup's steps too).
type WindowsConfig struct {
	Setup string
	Env   map[string]string
}

// Declared says whether the project declares what its Windows jobs need.
func (w WindowsConfig) Declared() bool { return w.Setup != "" || len(w.Env) > 0 }

// retiredKeys described host jobs, which Takt no longer runs; takt.toml
// files that still set them keep working.
var retiredKeys = map[string]bool{"requires": true, "prepare.inputs": true, "prepare.requires": true}

// SecretSource defines where a Takt env-var secret is read at submit time:
// an env var, a file in the repository, or (takt.yml) a value expanded like
// a double-quoted shell string, so `$(pass show api/key)` (any command that
// prints the secret) and `$TOKEN` work the way they do in a .env file.
type SecretSource struct {
	FromEnv  string `toml:"from_env"`
	FromFile string `toml:"from_file"`
	Value    string `toml:"-"`
}

// JobNames lists the named jobs, sorted.
func (c *Config) JobNames() []string {
	if c == nil {
		return nil
	}
	names := make([]string, 0, len(c.Jobs))
	for n := range c.Jobs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Job returns the named job, if the config has one by that name.
func (c *Config) Job(name string) (Job, bool) {
	if c == nil {
		return Job{}, false
	}
	j, ok := c.Jobs[name]
	return j, ok
}

// SecretsFor is what a job gets: the project's secrets, plus (for a named
// job) the job's own, which win by name.
func (c *Config) SecretsFor(job string) map[string]SecretSource {
	if c == nil {
		return nil
	}
	out := map[string]SecretSource{}
	for k, v := range c.Secrets {
		out[k] = v
	}
	if j, ok := c.Jobs[job]; ok {
		for k, v := range j.Secrets {
			out[k] = v
		}
	}
	return out
}

// yamlNames are takt.yml's spellings, read before takt.toml.
var yamlNames = []string{"takt.yml", "takt.yaml"}

// FindAndLoad walks up from dir to the repository root looking for
// takt.yml (or takt.yaml) and takt.toml, and reads what it finds in the
// first directory that has either. When both are there, takt.yml wins key
// by key and takt.toml fills in what it leaves out, so a project can add
// named jobs without moving its takt.toml first.
// Returns (nil, root, nil) when there is no config; root is "" outside git.
func FindAndLoad(dir string) (*Config, string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", err
	}
	cur := abs
	for {
		ymlPath := ""
		for _, n := range yamlNames {
			if isFile(filepath.Join(cur, n)) {
				ymlPath = filepath.Join(cur, n)
				break
			}
		}
		tomlPath := filepath.Join(cur, "takt.toml")
		hasTOML := isFile(tomlPath)
		if ymlPath != "" || hasTOML {
			var yml, tml *Config
			if ymlPath != "" {
				if yml, err = LoadYAML(ymlPath); err != nil {
					return nil, cur, err
				}
			}
			if hasTOML {
				if tml, err = Load(tomlPath); err != nil {
					return nil, cur, err
				}
			}
			return merge(yml, tml), cur, nil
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

// merge lays takt.yml over takt.toml: the image (image or dockerfile, as
// one choice), prepare and each secret come from takt.yml when it sets
// them, else from takt.toml.
func merge(yml, tml *Config) *Config {
	if yml == nil {
		return tml
	}
	if tml == nil {
		return yml
	}
	out := *yml
	out.Files = append(append([]string{}, yml.Files...), tml.Files...)
	out.Warnings = append(append([]string{}, yml.Warnings...), tml.Warnings...)
	out.Unknown = append(append([]string{}, yml.Unknown...), tml.Unknown...)
	if out.Image == "" && out.Dockerfile == "" {
		out.Image, out.Dockerfile = tml.Image, tml.Dockerfile
	}
	if out.Prepare.Command == "" {
		out.Prepare = tml.Prepare
	}
	if len(tml.Secrets) > 0 {
		secrets := map[string]SecretSource{}
		for k, v := range tml.Secrets {
			secrets[k] = v
		}
		for k, v := range yml.Secrets {
			secrets[k] = v
		}
		out.Secrets = secrets
	}
	return &out
}

// Load parses a takt.toml file and validates its schema.
func Load(path string) (*Config, error) {
	var cfg Config
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.Files = []string{filepath.Base(path)}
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
	if len(cfg.Unknown) > 0 {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("takt.toml: ignoring %s (not a key Takt reads)", strings.Join(cfg.Unknown, ", ")))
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

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
