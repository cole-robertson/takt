package config

import (
	"os"
	"path/filepath"
	"sort"
)

// Config is a project's takt.yml: the image jobs run in, a prepare
// command, secrets, and named jobs. Every key is optional; most projects
// have no config at all.
type Config struct {
	Image      string                  // run jobs in this image instead of a detected one
	Dockerfile string                  // build jobs' image from this Dockerfile
	Prepare    PrepareConfig           // runs before each job, in its container or macOS VM
	Secrets    map[string]SecretSource // resolved by the submitter, sealed to the worker
	Jobs       map[string]Job          // named jobs, run with `takt run <name>`
	Windows    WindowsConfig           // what the project's Windows jobs need
	With       []string                // other local repositories every job builds against, absolute
	Local      []string                // commands the agents' hook lets run in the session (takt hook pre-tool)
	Hook       string                  // what the agents' hook does with heavy work: "" or "rewrite" (move it into a Takt job), "deny" (refuse it)

	// Warnings are one-line notes for the submitter (keys Takt doesn't
	// read), never errors.
	Warnings []string
}

// PrepareConfig is a command that runs before each job, where the job runs.
type PrepareConfig struct {
	Command string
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

// SecretSource defines where a Takt env-var secret is read at submit time:
// an env var, a file in the repository, or (takt.yml) a value expanded like
// a double-quoted shell string, so `$(pass show api/key)` (any command that
// prints the secret) and `$TOKEN` work the way they do in a .env file.
type SecretSource struct {
	FromEnv  string
	FromFile string
	Value    string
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

// FindAndLoad walks up from dir to the repository root looking for
// takt.yml, and reads the first it finds. It returns (nil, root, nil) when
// there is none; root is "" outside git.
func FindAndLoad(dir string) (*Config, string, error) {
	cur, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", err
	}
	for {
		ymlPath, tomlPath := filepath.Join(cur, "takt.yml"), filepath.Join(cur, "takt.toml")
		hasYML, hasTOML := isFile(ymlPath), isFile(tomlPath)
		if hasYML || hasTOML {
			var yml *Config
			if hasYML {
				if yml, err = LoadYAML(ymlPath); err != nil || !hasTOML {
					return yml, cur, err
				}
			}
			tml, err := LoadTOML(tomlPath)
			if err != nil {
				return nil, cur, err
			}
			cfg := mergeTOML(yml, tml)
			cfg.Warnings = append(cfg.Warnings, TOMLNote)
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

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
