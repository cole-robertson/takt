package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Tart runs a Mac's VMs: a fresh macOS VM per macOS job (macvm.go), and the
// Linux VM container jobs run in, which starts on demand (linuxvm.go).

func tartBin() string {
	home, _ := os.UserHomeDir()
	for _, p := range []string{filepath.Join(home, ".local", "bin", "tart"), "/opt/homebrew/bin/tart", "/usr/local/bin/tart"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("tart"); err == nil {
		return p
	}
	return ""
}

// ensureTart installs Tart for this user when a Mac has none, as the join
// line's installer does: into ~/Applications, linked from ~/.local/bin.
func ensureTart() error {
	if runtime.GOOS != "darwin" || tartBin() != "" {
		return nil
	}
	fmt.Println("takt: installing Tart, which runs this Mac's VMs")
	home, _ := os.UserHomeDir()
	script := `set -e; tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/tart.tar.gz" https://github.com/cirruslabs/tart/releases/latest/download/tart.tar.gz
mkdir -p "$HOME/Applications" "$HOME/.local/bin"
tar -xzf "$tmp/tart.tar.gz" -C "$HOME/Applications"
ln -sf "$HOME/Applications/tart.app/Contents/MacOS/tart" "$HOME/.local/bin/tart"`
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("installing Tart: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// tartList is what Tart holds from source: "local" for its VMs, "oci" for
// downloaded images, "" for both. It is nil when Tart can't be asked.
func tartList(source string) map[string]bool {
	if tartBin() == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	args := []string{"list", "--quiet"}
	if source != "" {
		args = append(args, "--source", source)
	}
	out, err := tart(ctx, args...)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, l := range strings.Fields(out) {
		seen[l] = true
	}
	return seen
}

// tartHas says whether list holds image, by its tag or, pulled by digest,
// by its repository.
func tartHas(list map[string]bool, image string) bool {
	if list[image] {
		return true
	}
	byDigest := strings.TrimSuffix(image, ":latest") + "@"
	for l := range list {
		if strings.HasPrefix(l, byDigest) {
			return true
		}
	}
	return false
}

func tart(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, tartBin(), args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), &tartError{args: args, err: err, out: string(out)}
	}
	return string(out), nil
}

type tartError struct {
	args []string
	err  error
	out  string
}

func (e *tartError) Error() string {
	return "tart " + strings.Join(e.args, " ") + ": " + e.err.Error() + ": " + strings.TrimSpace(lastLines(e.out, 4))
}

// vmExec runs a shell script inside a VM through Tart's guest agent.
func vmExec(ctx context.Context, vm, script string) (string, error) {
	cmd := exec.CommandContext(ctx, tartBin(), "exec", "-i", vm, "/bin/sh", "-s")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), &tartError{args: []string{"exec", vm}, err: err, out: string(out)}
	}
	return string(out), nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
