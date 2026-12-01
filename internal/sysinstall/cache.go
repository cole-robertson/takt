package sysinstall

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Where a per-user install kept its cache matters when it moves in: a cache
// someone put on a disk of its own (TAKT_CACHE_DIR, often a bigger or
// faster one) stays there, now the account's, instead of filling the
// system disk again from scratch. The person may have set it in several
// places; the first that says wins: their services' units, the environment
// their running worker had, their service manager's environment, their
// login environment files.

// InvokingUser is who ran this as an administrator: SUDO_USER under sudo,
// the user PKEXEC_UID names under pkexec, else "".
func InvokingUser() string {
	if u := os.Getenv("SUDO_USER"); u != "" {
		return u
	}
	if id := os.Getenv("PKEXEC_UID"); id != "" {
		if _, err := strconv.Atoi(id); err == nil {
			if out, err := exec.Command("id", "-un", id).Output(); err == nil {
				return strings.TrimSpace(string(out))
			}
		}
	}
	return ""
}

// parseEnvLines reads KEY=VALUE lines (environment.d, a manager's
// show-environment, EnvironmentFile), quotes stripped, comments skipped,
// $HOME, ${HOME} and a leading ~ expanded to home. Later lines win.
func parseEnvLines(text, home string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" || strings.ContainsAny(k, " \t") {
			continue
		}
		out[k] = expandHome(strings.Trim(strings.TrimSpace(v), `"'`), home)
	}
	return out
}

// parseEnviron reads a process's environment (/proc/<pid>/environ).
func parseEnviron(data []byte) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(string(data), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

func expandHome(v, home string) string {
	if home == "" {
		return v
	}
	v = strings.ReplaceAll(v, "${HOME}", home)
	v = strings.ReplaceAll(v, "$HOME", home)
	if v == "~" || strings.HasPrefix(v, "~/") {
		v = home + v[1:]
	}
	return v
}

// environmentD is what the person's ~/.config/environment.d/*.conf set,
// in the order systemd reads them.
func environmentD(home string) map[string]string {
	files, _ := filepath.Glob(filepath.Join(home, ".config", "environment.d", "*.conf"))
	sort.Strings(files)
	out := map[string]string{}
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			for k, v := range parseEnvLines(string(b), home) {
				out[k] = v
			}
		}
	}
	return out
}

// plistEnv is a launchd plist's EnvironmentVariables entry for key.
var plistEnvRe = regexp.MustCompile(`<key>(TAKT_STATE_DIR|TAKT_CACHE_DIR)</key>\s*<string>([^<]+)</string>`)

func plistEnv(text string) map[string]string {
	out := map[string]string{}
	for _, m := range plistEnvRe.FindAllStringSubmatch(text, -1) {
		out[m[1]] = m[2]
	}
	return out
}

// firstDirs merges the Takt directory overrides of each source, the first
// source to name one winning; only absolute paths count.
func firstDirs(sources ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, src := range sources {
		for _, k := range []string{"TAKT_STATE_DIR", "TAKT_CACHE_DIR"} {
			if v := src[k]; out[k] == "" && filepath.IsAbs(v) {
				out[k] = filepath.Clean(v)
			}
		}
	}
	return out
}

// keepCacheInPlace says whether the person's cache dir stays where it is
// for the system install: a dir of its own (an override), outside their
// home, which the account can't reach into.
func keepCacheInPlace(dir, home string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(home, dir)
	return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// cacheNote says where a kept cache is, for the installer's report.
func cacheNote(dir string) string {
	return fmt.Sprintf("Takt's cache stays in %s, where the per-user install kept it (TAKT_CACHE_DIR), now the account's: nothing is downloaded again", dir)
}

// applyCacheOption points sys at the cache dir an administrator named
// (takt setup --cache), and says when that leaves an earlier one behind.
func applyCacheOption(cache, current string) (string, string, error) {
	if cache == "" {
		return current, "", nil
	}
	abs, err := filepath.Abs(cache)
	if err != nil {
		return current, "", err
	}
	if current != "" && filepath.Clean(current) != abs && !isEmptyDir(current) {
		return abs, fmt.Sprintf("Takt's cache is %s from now on; %s stays as it is (delete it when you like)", abs, current), nil
	}
	return abs, "", nil
}
