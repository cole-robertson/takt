package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A new Mac has no ~/.zprofile, so takt in ~/.local/bin was found by no
// window: the install adds the folder to the login shell's profile once,
// says what to type in this window, and the uninstall takes it out again.
func TestEnsureOnPathNewMac(t *testing.T) {
	t.Setenv("ZDOTDIR", "")
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "bin")
	sp, err := EnsureOnPath(dir, home, "/bin/zsh", "", "/usr/bin:/bin", "/usr/bin:/bin")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(home, ".zprofile"))
	if !strings.Contains(string(data), `export PATH="$HOME/.local/bin:$PATH"`) {
		t.Fatalf(".zprofile: %q", data)
	}
	got := strings.Join(sp.Lines(), "\n")
	for _, want := range []string{"Takt added it to your PATH in ~/.zprofile", "new Terminal windows find takt", "In this window", `export PATH="$HOME/.local/bin:$PATH"`} {
		if !strings.Contains(got, want) {
			t.Errorf("says %q, missing %q", got, want)
		}
	}
	// Again: no second line.
	if _, err := EnsureOnPath(dir, home, "/bin/zsh", "", "/usr/bin:/bin", "/usr/bin:/bin"); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(filepath.Join(home, ".zprofile"))
	if string(again) != string(data) {
		t.Errorf("added twice: %q", again)
	}
	if changed := RemoveShellPath(home); len(changed) != 1 {
		t.Errorf("uninstall changed %v", changed)
	}
	if _, err := os.Stat(filepath.Join(home, ".zprofile")); !os.IsNotExist(err) {
		t.Errorf("the .zprofile Takt made for its line stays: %v", err)
	}
}

// A profile the person has keeps what they wrote, before and after.
func TestEnsureOnPathKeepsProfile(t *testing.T) {
	t.Setenv("ZDOTDIR", "")
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "bin")
	own := "eval \"$(/opt/homebrew/bin/brew shellenv)\""
	_ = os.WriteFile(filepath.Join(home, ".zprofile"), []byte(own), 0o644)
	if _, err := EnsureOnPath(dir, home, "zsh", "", "/usr/bin", ""); err != nil {
		t.Fatal(err)
	}
	RemoveShellPath(home)
	data, _ := os.ReadFile(filepath.Join(home, ".zprofile"))
	if strings.TrimSpace(string(data)) != own {
		t.Errorf("after uninstall: %q", data)
	}
}

// Nothing to do where this window has the folder; only this window's line
// where new windows have it already; a note, never an edit, for a shell
// Takt doesn't know; bash's own file and fish's syntax for theirs.
func TestEnsureOnPathCases(t *testing.T) {
	t.Setenv("ZDOTDIR", "")
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "bin")
	if sp, _ := EnsureOnPath(dir, home, "zsh", "", "/usr/bin:"+dir, ""); sp.Lines() != nil {
		t.Errorf("on PATH already: %q", sp.Lines())
	}
	sp, _ := EnsureOnPath(dir, home, "zsh", "", "/usr/bin", "/usr/bin:"+dir)
	if sp.File != "" || !strings.Contains(strings.Join(sp.Lines(), "\n"), "new Terminal windows find takt") {
		t.Errorf("login PATH has it: %+v %q", sp, sp.Lines())
	}
	sp, _ = EnsureOnPath(dir, home, "/usr/local/bin/nu", "", "/usr/bin", "")
	if !sp.Unknown || !strings.Contains(sp.Lines()[0], "~/.local/bin/takt") {
		t.Errorf("unknown shell: %+v", sp)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("wrote files for an unknown shell: %v", entries)
	}
	_ = os.WriteFile(filepath.Join(home, ".profile"), []byte("# mine\n"), 0o644)
	if sp, _ = EnsureOnPath(dir, home, "/bin/bash", "", "/usr/bin", ""); sp.File != "~/.profile" {
		t.Errorf("bash with only ~/.profile: %+v", sp)
	}
	sp, _ = EnsureOnPath(dir, home, "/opt/homebrew/bin/fish", "", "/usr/bin", "")
	if sp.File != "~/.config/fish/conf.d/takt.fish" || !strings.HasPrefix(sp.Export, "set -gx PATH") {
		t.Errorf("fish: %+v", sp)
	}
	if changed := RemoveShellPath(home); len(changed) != 2 {
		t.Errorf("uninstall changed %v", changed)
	}
}
