//go:build linux

package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/install"
	"takt.now/takt/internal/paths"
)

// takt remove left Takt's slices, ~/.cache/takt and its Docker images on a
// machine someone kept: its worker stopped its own service first, which
// ended it mid clean-up. Now it removes what Takt made, keeps what other
// projects may share, and says how to remove that too.
func TestARemovedWorkerCleansWhatTaktMade(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "TAKT_STATE_DIR", "TAKT_CACHE_DIR"} {
		t.Setenv(k, "")
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	fake := "#!/bin/sh\necho \"$*\" >> " + calls + "\n" +
		"case \"$*\" in\n" +
		"  'ps -aq --filter label=takt.job') echo c1 ;;\n" +
		"  'image ls -q --filter label=takt.repo') printf 'i1\\ni1\\ni2\\n' ;;\n" +
		"  'volume ls -q --filter label=takt.cache') echo takt-webapp-volcache ;;\n" +
		"esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	write := func(p string) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(home, ".local", "bin", "takt")
	made := append([]string{
		linkConfigPath(),
		filepath.Join(paths.DefaultCacheDir(), "worktrees", "repo", "job", "file"),
		filepath.Join(paths.StateDir(), "worker.log"),
		exe,
	}, install.SliceUnits(home)...)
	for _, p := range made {
		write(p)
	}

	notes := removeWorkerFiles(context.Background(), home, exe)
	for _, p := range made {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	if _, err := os.Stat(paths.DefaultCacheDir()); err == nil {
		t.Errorf("%s is still there", paths.DefaultCacheDir())
	}
	got, _ := os.ReadFile(calls)
	for _, want := range []string{"rm -f c1", "image rm -f i1 i2", "volume rm -f takt-webapp-volcache"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("docker wasn't asked to %q:\n%s", want, got)
		}
	}
	if all := strings.Join(notes, "\n"); !strings.Contains(all, "docker image prune -a") || !strings.Contains(all, "docker builder prune") {
		t.Errorf("it doesn't say what it keeps and how to remove it: %q", notes)
	}

	// The coordinator's own machine keeps its files: its database lives there.
	write(filepath.Join(paths.StateDir(), "takt.db"))
	write(exe)
	notes = removeWorkerFiles(context.Background(), home, exe)
	if _, err := os.Stat(exe); err != nil || !strings.Contains(strings.Join(notes, " "), "coordinator runs here") {
		t.Fatalf("the coordinator's machine lost its files: %v %q", err, notes)
	}
}
