package install

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// A per-user install puts takt in ~/.local/bin, which a new Mac's shells
// don't have on their PATH: it has no ~/.zprofile, so every next step
// (takt status, takt run) failed with "command not found", in this window
// and in new ones. So the installer and the join line add the folder to
// the PATH of the login shell the person uses (zsh, a Mac's default, reads
// ~/.zprofile), and say what to type in the window they are in, which no
// program can change. A shell Takt doesn't know gets a note, never an edit
// to another shell's file. On Linux the installer's own note says it.

// shellPathMarker is the comment above the line Takt adds, so it adds it
// once and takt uninstall finds it again.
const shellPathMarker = "# Added by Takt's installer: takt lives in this folder"

// ShellPath is what EnsureOnPath did for a folder.
type ShellPath struct {
	Dir     string // the folder takt is in, as the person reads it (~/.local/bin)
	File    string // the file it added the folder to, as the person reads it; "" when it added it to none
	Export  string // the line that puts the folder on this window's PATH; "" when PATH has it
	Unknown bool   // a shell Takt has no file for: the person adds the folder
}

// shellProfile is the file a login shell named shell (its path, or its
// name) reads at login, under home, where Takt adds its PATH line; "" for
// a shell Takt doesn't know. Bash reads the first of its three that is
// there, so the line goes in that one.
func shellProfile(shell, home, zdotdir string) string {
	switch filepath.Base(shell) {
	case "zsh":
		if zdotdir != "" {
			return filepath.Join(zdotdir, ".zprofile")
		}
		return filepath.Join(home, ".zprofile")
	case "bash":
		for _, f := range []string{".bash_profile", ".bash_login", ".profile"} {
			if _, err := os.Stat(filepath.Join(home, f)); err == nil {
				return filepath.Join(home, f)
			}
		}
		return filepath.Join(home, ".bash_profile")
	case "fish":
		return filepath.Join(home, ".config", "fish", "conf.d", "takt.fish")
	case "sh", "dash", "ksh":
		return filepath.Join(home, ".profile")
	}
	return ""
}

// shellDir is dir as a shell line writes it: under home, from $HOME.
func shellDir(dir, home string) string {
	if rel, err := filepath.Rel(home, dir); err == nil && !strings.HasPrefix(rel, "..") && rel != "." {
		return "$HOME/" + filepath.ToSlash(rel)
	}
	return dir
}

// pathLines are the line for shell's profile and the one for this window.
func pathLines(shell, dir, home string) (profile, window string) {
	d := shellDir(dir, home)
	if filepath.Base(shell) == "fish" {
		return fmt.Sprintf("contains -- \"%s\" $PATH; or set -gx PATH \"%s\" $PATH", d, d), fmt.Sprintf("set -gx PATH \"%s\" $PATH", d)
	}
	line := fmt.Sprintf("export PATH=\"%s:$PATH\"", d)
	return line, line
}

// onPath says whether dir is one of PATH's folders (colon or space
// separated: fish prints its PATH with spaces).
func onPath(dir, path string) bool {
	clean := filepath.Clean(dir)
	for _, p := range strings.FieldsFunc(path, func(r rune) bool { return r == ':' || r == ' ' || r == '\n' }) {
		if filepath.Clean(p) == clean {
			return true
		}
	}
	return false
}

// tilde writes p under home as ~/..., the way the person reads it.
func tilde(p, home string) string {
	if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") && rel != "." {
		return "~/" + filepath.ToSlash(rel)
	}
	return p
}

// EnsureOnPath puts dir on the PATH of new windows of the person's login
// shell (shell, from $SHELL), unless that shell's login PATH has it
// already (loginPath, "" when it can't be read): it adds a line to the
// shell's profile under home, once. path is this process's PATH: a window
// with dir on it needs nothing.
func EnsureOnPath(dir, home, shell, zdotdir, path, loginPath string) (ShellPath, error) {
	sp := ShellPath{Dir: tilde(dir, home)}
	if onPath(dir, path) {
		return sp, nil
	}
	profile, window := pathLines(shell, dir, home)
	file := shellProfile(shell, home, zdotdir)
	if file == "" {
		sp.Unknown = true
		return sp, nil
	}
	sp.Export = window
	if onPath(dir, loginPath) {
		return sp, nil // new windows have it already
	}
	data, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return sp, err
	}
	if strings.Contains(string(data), shellPathMarker) {
		return sp, nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return sp, err
	}
	add := shellPathMarker + "\n" + profile + "\n"
	if len(data) > 0 {
		add = "\n" + add
		if !strings.HasSuffix(string(data), "\n") {
			add = "\n" + add
		}
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return sp, err
	}
	defer f.Close()
	if _, err := f.WriteString(add); err != nil {
		return sp, err
	}
	sp.File = tilde(file, home)
	return sp, nil
}

// Lines are what the person reads about it: nothing when this window has
// takt already.
func (sp ShellPath) Lines() []string {
	switch {
	case sp.Unknown:
		return []string{fmt.Sprintf("takt is in %s, which isn't on your PATH: add that folder to your shell's PATH, or run %s/takt.", sp.Dir, sp.Dir)}
	case sp.Export == "":
		return nil
	case sp.File != "":
		return []string{
			fmt.Sprintf("takt is in %s: Takt added it to your PATH in %s, so new Terminal windows find takt.", sp.Dir, sp.File),
			"In this window, run this first:",
			"  " + sp.Export,
		}
	}
	return []string{
		fmt.Sprintf("takt is in %s: new Terminal windows find takt. In this window, run this first:", sp.Dir),
		"  " + sp.Export,
	}
}

// loginShellPath is the PATH a new window of shell starts with, "" when
// it can't tell in a few seconds.
func loginShellPath(shell string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-l", "-c", "echo $PATH")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// SayShellPath puts exe's folder on the person's PATH on a Mac and says
// what to do in this window, after a per-user install or join. As root, or
// for a whole-machine install (takt in /usr/local/bin), it does nothing.
func SayShellPath(out io.Writer, exe string) {
	if runtime.GOOS != "darwin" || os.Geteuid() == 0 {
		return
	}
	if _, ok := paths.SystemInstall(); ok {
		return
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	if !inside(home, exe) {
		return // /usr/local/bin, or Homebrew's: on every shell's PATH already
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh" // a Mac's default
	}
	dir := filepath.Dir(exe)
	login := ""
	if !onPath(dir, os.Getenv("PATH")) && shellProfile(shell, home, os.Getenv("ZDOTDIR")) != "" {
		login = loginShellPath(shell)
	}
	sp, err := EnsureOnPath(dir, home, shell, os.Getenv("ZDOTDIR"), os.Getenv("PATH"), login)
	if err != nil {
		fmt.Fprintf(out, "\ntakt is in %s, which isn't on your PATH, and adding it failed (%v): add it to your shell's PATH, or run %s/takt.\n", sp.Dir, err, sp.Dir)
		return
	}
	if lines := sp.Lines(); len(lines) > 0 {
		fmt.Fprintln(out)
		for _, l := range lines {
			fmt.Fprintln(out, l)
		}
	}
}

// RemoveShellPath takes the line EnsureOnPath added out of the profiles
// it may have gone in, and returns the files it changed.
func RemoveShellPath(home string) []string {
	var changed []string
	for _, f := range []string{".zprofile", ".bash_profile", ".bash_login", ".profile"} {
		p := filepath.Join(home, f)
		if z := os.Getenv("ZDOTDIR"); z != "" && f == ".zprofile" {
			p = filepath.Join(z, f)
		}
		data, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(data), shellPathMarker) {
			continue
		}
		var keep []string
		lines := strings.Split(string(data), "\n")
		for i := 0; i < len(lines); i++ {
			if lines[i] == shellPathMarker {
				i++ // and the line under it
				if len(keep) > 0 && keep[len(keep)-1] == "" {
					keep = keep[:len(keep)-1] // the blank line Takt put before it
				}
				continue
			}
			keep = append(keep, lines[i])
		}
		rest := strings.Join(keep, "\n")
		if strings.TrimSpace(rest) == "" {
			// Takt made the file for that line alone (a new Mac has no ~/.zprofile).
			if os.Remove(p) == nil {
				changed = append(changed, p)
			}
			continue
		}
		if os.WriteFile(p, []byte(rest), 0o644) == nil {
			changed = append(changed, p)
		}
	}
	fish := filepath.Join(home, ".config", "fish", "conf.d", "takt.fish")
	if data, err := os.ReadFile(fish); err == nil && strings.HasPrefix(string(data), shellPathMarker) && os.Remove(fish) == nil {
		changed = append(changed, fish)
	}
	return changed
}
