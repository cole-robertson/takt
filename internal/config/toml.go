package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// takt.toml is takt.yml's predecessor, still read for the projects that
// have one: the image (image or dockerfile), [prepare] command, and
// [secrets]. When a project has both, takt.yml wins key by key and
// takt.toml fills in the rest, as before takt.yml took over. Every submit
// that reads it says how to move over (TOMLNote), and `takt config
// migrate` writes the takt.yml.

// TOMLNote is the line a submit that reads a takt.toml prints.
const TOMLNote = "takt.toml is read for now; rename it to takt.yml (same keys): `takt config migrate` converts it"

type tomlConfig struct {
	Image      string                   `toml:"image"`
	Dockerfile string                   `toml:"dockerfile"`
	Prepare    struct{ Command string } `toml:"prepare"`
	Secrets    map[string]tomlSecret    `toml:"secrets"`
}

type tomlSecret struct {
	FromEnv  string `toml:"from_env"`
	FromFile string `toml:"from_file"`
}

// retiredTOMLKeys described host jobs, which Takt no longer runs; takt.toml
// files that still set them keep working without a word.
var retiredTOMLKeys = map[string]bool{"requires": true, "prepare.inputs": true, "prepare.requires": true}

// LoadTOML reads a takt.toml as Takt always has.
func LoadTOML(path string) (*Config, error) {
	var t tomlConfig
	md, err := toml.DecodeFile(path, &t)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg := &Config{Image: t.Image, Dockerfile: t.Dockerfile, Prepare: PrepareConfig{Command: t.Prepare.Command}}
	if cfg.Image != "" && cfg.Dockerfile != "" {
		return nil, fmt.Errorf("%s: set image or dockerfile, not both", path)
	}
	for name, src := range t.Secrets {
		if src.FromEnv != "" && src.FromFile != "" {
			return nil, fmt.Errorf("%s: secret %q cannot set both from_env and from_file", path, name)
		}
		if src.FromEnv == "" && src.FromFile == "" {
			src.FromEnv = name
		}
		if cfg.Secrets == nil {
			cfg.Secrets = map[string]SecretSource{}
		}
		cfg.Secrets[name] = SecretSource{FromEnv: src.FromEnv, FromFile: src.FromFile}
	}
	var unknown []string
	undecoded := md.Undecoded()
	for _, k := range undecoded {
		key := k.String()
		if retiredTOMLKeys[key] {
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
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("takt.toml: ignoring %s (not a key Takt reads)", strings.Join(unknown, ", ")))
	}
	return cfg, nil
}

// mergeTOML lays takt.yml over takt.toml: the image (image or dockerfile,
// as one choice), prepare and each secret come from takt.yml when it sets
// them, else from takt.toml.
func mergeTOML(yml, tml *Config) *Config {
	if yml == nil {
		return tml
	}
	out := *yml
	out.Warnings = append(append([]string{}, yml.Warnings...), tml.Warnings...)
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

// MigrateTOML writes dir's takt.yml from its takt.toml, and returns the
// takt.yml path. It refuses when dir has a takt.yml already (merge them by
// hand: takt.yml wins key by key), and leaves takt.toml for the person to
// delete.
func MigrateTOML(dir string) (string, error) {
	src, dst := filepath.Join(dir, "takt.toml"), filepath.Join(dir, "takt.yml")
	if isFile(dst) {
		return "", fmt.Errorf("%s exists already; move what takt.toml sets into it by hand (takt.yml wins key by key), then delete takt.toml", dst)
	}
	cfg, err := LoadTOML(src)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(dst, []byte(TOMLToYAML(cfg)), 0o644); err != nil {
		return "", err
	}
	return dst, nil
}

// TOMLToYAML is cfg, read from a takt.toml, as takt.yml says it.
func TOMLToYAML(cfg *Config) string {
	q := func(s string) string {
		if s == "" || strings.ContainsAny(s, ":#{}[],&*!|>'\"%@`") || strings.TrimSpace(s) != s {
			return "'" + strings.ReplaceAll(s, "'", "''") + "'"
		}
		return s
	}
	var b strings.Builder
	b.WriteString("# Converted from takt.toml by takt config migrate. Delete takt.toml once this works.\n")
	switch {
	case cfg.Image != "":
		b.WriteString("image: " + q(cfg.Image) + "\n")
	case cfg.Dockerfile != "":
		b.WriteString("image: " + q(cfg.Dockerfile) + "\n")
	}
	if cfg.Prepare.Command != "" {
		b.WriteString("prepare: " + q(cfg.Prepare.Command) + "\n")
	}
	if len(cfg.Secrets) > 0 {
		names := make([]string, 0, len(cfg.Secrets))
		for n := range cfg.Secrets {
			names = append(names, n)
		}
		sort.Strings(names)
		b.WriteString("secrets:\n")
		for _, n := range names {
			s := cfg.Secrets[n]
			switch {
			case s.FromFile != "":
				b.WriteString("  " + n + ": { from_file: " + q(s.FromFile) + " }\n")
			case s.FromEnv == n:
				b.WriteString("  " + n + ":\n")
			default:
				b.WriteString("  " + n + ": { from_env: " + q(s.FromEnv) + " }\n")
			}
		}
	}
	return b.String()
}
