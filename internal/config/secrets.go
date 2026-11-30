package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// secretCommandTimeout bounds a `$(...)` in a secret's value, so a locked
// password manager fails the lookup instead of hanging the submit.
var secretCommandTimeout = 60 * time.Second

// ResolveSecrets reads the project's secrets on the submitter machine.
func (c *Config) ResolveSecrets(repoRoot string) (map[string]string, error) {
	return ResolveSecrets(repoRoot, c.Secrets)
}

// ResolveSecrets reads each secret on the submitter machine: from its env
// var, its file (falling back to the main checkout from a linked worktree),
// or its value expanded like a double-quoted shell string.
func ResolveSecrets(repoRoot string, srcs map[string]SecretSource) (map[string]string, error) {
	if len(srcs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(srcs))
	for name, src := range srcs {
		switch {
		case src.FromFile != "":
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
		case src.Value != "":
			val, err := expand(repoRoot, src.Value)
			if err != nil {
				return nil, fmt.Errorf("secret %q: %w", name, err)
			}
			if val == "" {
				return nil, fmt.Errorf("secret %q is empty after expanding its value (is the variable set?)", name)
			}
			out[name] = val
		default:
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

// expand evaluates v the way a .env file's double-quoted value is: $VAR,
// ${VAR} and $(command) expand, in repoRoot. A value with none of them is
// taken as it is. Errors never include the value or its output.
func expand(repoRoot, v string) (string, error) {
	if !strings.ContainsAny(v, "$`\\") {
		return v, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), secretCommandTimeout)
	defer cancel()
	// An assignment's status is its command substitution's, so set -e makes
	// a failing $(...) fail the lookup instead of giving an empty secret.
	cmd := exec.CommandContext(ctx, "sh", "-c", `set -e; takt_secret="`+v+`"; printf '%s' "$takt_secret"`)
	cmd.Dir = repoRoot
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("its value took over %s to expand (is a password manager locked?)", secretCommandTimeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if msg != "" {
			return "", fmt.Errorf("expanding its value failed (%v): %s", err, msg)
		}
		return "", fmt.Errorf("expanding its value failed (%v)", err)
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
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
