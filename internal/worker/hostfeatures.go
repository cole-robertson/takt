package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// appendHostFeatures adds the tools a machine has for jobs that run on it
// directly (--here, a Windows machine's native jobs) and that projects ask
// for by name: --feature browser, postgres, ruby, go, node, xcode. Container
// jobs bring their own tools, but a job that asks for one of these must
// still find a machine that offers it.
func appendHostFeatures(features []string) []string {
	has := map[string]bool{}
	for _, f := range features {
		has[f] = true
	}
	add := func(f string) {
		if !has[f] {
			has[f] = true
			features = append(features, f)
		}
	}
	home, _ := os.UserHomeDir()
	onPath := func(names ...string) bool {
		for _, n := range names {
			if _, err := exec.LookPath(n); err == nil {
				return true
			}
			// mise puts its tools on PATH only in a shell; a service sees
			// its shims.
			if _, err := os.Stat(filepath.Join(home, ".local", "share", "mise", "shims", n)); err == nil {
				return true
			}
		}
		return false
	}
	for _, tool := range []string{"ruby", "go", "node"} {
		if onPath(tool) {
			add(tool)
		}
	}
	if runtime.GOOS == "windows" {
		add("powershell")
	}
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if exec.CommandContext(ctx, "xcode-select", "-p").Run() == nil {
			add("xcode")
			// xcrun without developer tools opens Apple's installer, so
			// ask only once xcode-select knows a developer directory.
			if exec.CommandContext(ctx, "xcrun", "simctl", "list", "devices").Run() == nil {
				add("ios-simulator")
			}
		}
		cancel()
	}
	postgres := onPath("pg_ctl", "postgres") || has["docker"]
	if !postgres {
		matches, _ := filepath.Glob("/opt/homebrew/opt/postgresql*/bin/pg_ctl")
		postgres = len(matches) > 0
	}
	if postgres {
		add("postgres")
	}
	browser := onPath("chromium", "google-chrome", "google-chrome-stable", "chrome-headless-shell", "chromium-browser")
	if !browser {
		// A browser Playwright downloaded into its usual cache counts too.
		for _, dir := range []string{filepath.Join(home, ".cache", "ms-playwright"), filepath.Join(home, "Library", "Caches", "ms-playwright")} {
			if matches, _ := filepath.Glob(filepath.Join(dir, "chromium*")); len(matches) > 0 {
				browser = true
				break
			}
		}
	}
	if browser {
		add("chrome")
		add("browser")
	}
	// On a system install, --here jobs run as the people too, with theirs.
	for _, f := range peopleHostFeatures() {
		add(f)
	}
	return features
}
