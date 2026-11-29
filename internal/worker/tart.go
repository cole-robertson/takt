package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func shellQuoteAll(items []string) string {
	var q []string
	for _, s := range items {
		q = append(q, "'"+strings.ReplaceAll(s, "'", `'\''`)+"'")
	}
	return strings.Join(q, " ")
}
