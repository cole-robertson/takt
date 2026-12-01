//go:build !windows

package worker

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"

	"takt.now/takt/internal/paths"
)

// On a system install a --here job runs as the person whose checkout it is
// (here_unix.go), with their tools: ruby or node from their mise, a
// browser Playwright put in their cache. The worker's account can't see
// into their home, so it asks as each of them, through the same sudo rule,
// what they have, and offers that too. Their tools change rarely, and each
// ask is a line in the system's log, so an answer is kept for a while.

const peopleToolsTTL = 10 * time.Minute

// peopleToolsProbe prints the host features a person has, one per line,
// run as them with the folders their tools live in first on PATH.
const peopleToolsProbe = `export PATH="$HOME/.local/bin:$HOME/.local/share/mise/shims:$HOME/.cargo/bin:$HOME/.nix-profile/bin:/usr/local/bin:/opt/homebrew/bin:$PATH"
for t in ruby go node; do command -v "$t" >/dev/null 2>&1 && echo "$t"; done
if command -v pg_ctl >/dev/null 2>&1 || command -v postgres >/dev/null 2>&1 || ls /opt/homebrew/opt/postgresql*/bin/pg_ctl >/dev/null 2>&1; then echo postgres; fi
for b in chromium google-chrome google-chrome-stable chrome-headless-shell chromium-browser; do
  if command -v "$b" >/dev/null 2>&1; then echo browser; break; fi
done
if ls -d "$HOME"/.cache/ms-playwright/chromium* "$HOME"/Library/Caches/ms-playwright/chromium* >/dev/null 2>&1; then echo browser; fi
true`

var peopleTools struct {
	sync.Mutex
	at       time.Time
	features []string
}

// runAsPerson runs the probe as name; tests replace it.
var runAsPerson = func(ctx context.Context, name, script string) (string, error) {
	out, err := exec.CommandContext(ctx, "sudo", "-n", "-H", "-u", name, "--", "sh", "-c", script).Output()
	return string(out), err
}

// peopleHostFeatures is what the people of a system install have for
// their --here jobs (nil on a per-user install).
func peopleHostFeatures() []string {
	sys, ok := paths.SystemInstall()
	if !ok || len(sys.Users) == 0 {
		return nil
	}
	peopleTools.Lock()
	defer peopleTools.Unlock()
	if !peopleTools.at.IsZero() && time.Since(peopleTools.at) < peopleToolsTTL {
		return peopleTools.features
	}
	var feats []string
	seen := map[string]bool{}
	for _, name := range sys.Users {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		out, err := runAsPerson(ctx, name, peopleToolsProbe)
		cancel()
		if err != nil {
			continue // no sudo rule for them, or sudo isn't there: their tools stay unknown
		}
		for _, f := range strings.Fields(out) {
			if !seen[f] {
				seen[f] = true
				feats = append(feats, f)
			}
		}
	}
	if seen["browser"] {
		feats = append(feats, "chrome")
	}
	peopleTools.features, peopleTools.at = feats, time.Now()
	return feats
}
