package install

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"takt.now/takt/internal/agentcli"
)

// Herdr uses the existing command names, including "agent" for Cursor.
// Keep each executable in its own directory. Shells add a directory only
// when the actual command exists, so missing agents stay missing.
var agentCommands = agentcli.Commands()

const launcherMark = "# Takt agent sessions"
const launcherDir = ".local/share/takt/launchers"

func quoteShell(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func shim(takt, name string) string {
	return `#!/bin/sh
` + launcherMark + `
dir=${0%/*}
# Drop our entry before looking up the real command, including for probes.
p=:$PATH:
while [ "${p#*":$dir:"}" != "$p" ]; do
  p=${p%%":$dir:"*}:${p#*":$dir:"}
done
PATH=${p#:}
PATH=${PATH%:}
export PATH
if [ ! -t 0 ] || [ -n "$TAKT_JOB_ID$TAKT_ACCOUNT_PROBE" ] || [ "$TAKT_AGENTS" = off ] || [ ! -x ` + quoteShell(takt) + ` ]; then
  exec ` + name + ` "$@"
fi
exec ` + quoteShell(takt) + ` agent -- ` + name + ` "$@"
`
}

// Personal shell functions can themselves call takt agent with the result of
// "command -v". Resolve that case once, and keep shims out of descendant tools.
func UnwrapAgent(home string, argv []string) {
	if runtime.GOOS == "windows" || len(argv) == 0 {
		return
	}
	root := filepath.Join(home, launcherDir)
	dirs := filepath.SplitList(os.Getenv("PATH"))
	filtered := slices.DeleteFunc(dirs, func(dir string) bool {
		return filepath.Dir(dir) == root && slices.Contains(agentCommands, filepath.Base(dir))
	})
	if len(filtered) != len(dirs) {
		os.Setenv("PATH", strings.Join(filtered, string(os.PathListSeparator)))
	}
	name := filepath.Base(argv[0])
	if slices.Contains(agentCommands, name) && argv[0] == filepath.Join(root, name, name) {
		argv[0] = name
	}
}

// Core captures PATH once in a non-interactive login shell. Direct runs
// (including Desktop splits) inherit that PATH without reading an rc file.
func shellActivation(shell, takt string) string {
	names := strings.Join(agentCommands, " ")
	switch shell {
	case "fish":
		return launcherMark + `
if begin; status is-interactive; or set -q HC_LOGIN_CAPTURE; end; and not set -q TAKT_JOB_ID; and test "$TAKT_AGENTS" != off
    for _takt_cmd in ` + names + `
        set -l dir "$HOME/` + launcherDir + `/$_takt_cmd"
        # A shell startup tool may have put a real binary before Core's shim.
        if set -l index (contains -i -- "$dir" $PATH)
            set -eg PATH[$index]
        end
        if command -sq $_takt_cmd
            set -gx PATH "$dir" $PATH
        end
    end
end
`
	case "ps1":
		var b strings.Builder
		b.WriteString(launcherMark + "\n")
		for _, name := range agentCommands {
			fmt.Fprintf(&b, `if (-not $env:TAKT_JOB_ID -and $env:TAKT_AGENTS -ne 'off' -and (Get-Command %s -ErrorAction SilentlyContinue).CommandType -eq 'Application') {
    function global:%s { & %s agent -- %s @args }
}
`, name, name, psQuote(takt), name)
		}
		return b.String()
	default:
		return launcherMark + `
case "${HC_LOGIN_CAPTURE:-}:$-" in
  ?*:*|:*i*) if [ -z "${TAKT_JOB_ID:-}" ] && [ "${TAKT_AGENTS:-}" != off ]; then
    for _takt_cmd in ` + names + `; do
      _takt_dir="$HOME/` + launcherDir + `/$_takt_cmd"
      _takt_path=:$PATH:
      case "$_takt_path" in
        *":$_takt_dir:"*)
          _takt_path=${_takt_path%%":$_takt_dir:"*}:${_takt_path#*":$_takt_dir:"}
          PATH=${_takt_path#:}
          PATH=${PATH%:} ;;
      esac
      if command -v "$_takt_cmd" >/dev/null 2>&1; then PATH="$_takt_dir:$PATH"; fi
    done
    unset _takt_cmd _takt_dir _takt_path
    export PATH
  fi ;;
esac
`
	}
}

type profile struct{ path, shell, line string }

func profiles(home, shell string) []profile {
	var out []profile
	add := func(path, kind string) {
		src := "$HOME/" + launcherDir + "/activate." + kind
		line := `[ ! -r "` + src + `" ] || . "` + src + `"`
		if kind == "fish" {
			line = `test ! -r "` + src + `"; or source "` + src + `"`
		}
		if kind == "powershell" {
			kind = "ps1"
			src = "$HOME/" + launcherDir + "/activate.ps1"
			line = `if (Test-Path -LiteralPath "` + src + `") { . "` + src + `" }`
		}
		out = append(out, profile{path, kind, line + "  " + launcherMark + "\n"})
	}
	switch filepath.Base(shell) {
	case "sh", "dash", "ksh", "mksh":
		add(filepath.Join(home, ".profile"), "sh")
	case "bash":
		add(filepath.Join(home, ".bashrc"), "sh")
		add(shellProfile("bash", home, ""), "sh")
	case "zsh":
		dir := os.Getenv("ZDOTDIR")
		if !filepath.IsAbs(dir) || home != mustHome() {
			dir = home
		}
		add(filepath.Join(dir, ".zshrc"), "sh")
		add(filepath.Join(dir, ".zprofile"), "sh")
	case "fish":
		dir := os.Getenv("XDG_CONFIG_HOME")
		if !filepath.IsAbs(dir) || home != mustHome() {
			dir = filepath.Join(home, ".config")
		}
		add(filepath.Join(dir, "fish", "config.fish"), "fish")
	case "powershell":
		for _, dir := range []string{"PowerShell", "WindowsPowerShell"} {
			add(filepath.Join(home, "Documents", dir, "profile.ps1"), "powershell")
		}
	}
	return out
}

func userShell() string {
	if runtime.GOOS == "windows" {
		return "powershell"
	}
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	if runtime.GOOS == "darwin" {
		return "zsh"
	}
	return "bash"
}

// Keep a checksum in the script so upgrades and removal leave local edits alone.
func stamped(body string) string {
	return body + fmt.Sprintf("# takt-sha256 %x\n", sha256.Sum256([]byte(body)))
}

func managed(data string) bool {
	i := strings.LastIndex(data, "# takt-sha256 ")
	return i > 0 && strings.Contains(data[:i], launcherMark+"\n") && stamped(data[:i]) == data
}

func readRegular(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("leave non-regular file %s alone", path)
	}
	return os.ReadFile(path)
}

func writeManaged(path, body string) error {
	body = stamped(body)
	data, err := readRegular(path)
	if err == nil {
		if string(data) == body {
			return nil
		}
		if !managed(string(data)) {
			return fmt.Errorf("existing file %s is personal or edited", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".takt-launcher-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(body)
	if err := errors.Join(err, tmp.Chmod(0700), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func hasManagedLaunchers(home string) bool {
	root := filepath.Join(home, launcherDir)
	for _, shell := range []string{"fish", "sh", "ps1"} {
		if data, err := readRegular(filepath.Join(root, "activate."+shell)); err == nil && managed(string(data)) {
			return true
		}
	}
	return false
}

// RefreshLaunchers updates existing managed agent launchers and shell
// activation scripts to this build after an update. It never installs
// launchers for someone who hasn't enabled them, and leaves edited files alone.
func RefreshLaunchers(home string) {
	if !hasManagedLaunchers(home) {
		return
	}
	takt := runningTakt()
	if !filepath.IsAbs(takt) || strings.ContainsAny(takt, "\n\r") {
		return
	}
	if b := filepath.Base(takt); b != "takt" && b != "takt.exe" {
		return
	}
	root := filepath.Join(home, launcherDir)
	if runtime.GOOS != "windows" {
		for _, name := range agentCommands {
			_ = writeManaged(filepath.Join(root, name, name), shim(takt, name))
		}
	}
	for _, shell := range []string{"fish", "sh", "ps1"} {
		path := filepath.Join(root, "activate."+shell)
		if data, err := readRegular(path); err == nil && managed(string(data)) {
			_ = writeManaged(path, shellActivation(shell, takt))
		}
	}
}

func InstallLaunchers(home, takt string) error {
	if !filepath.IsAbs(takt) || strings.ContainsAny(takt, "\n\r") {
		return fmt.Errorf("agent launcher needs an absolute Takt path")
	}
	targets := profiles(home, userShell())
	if len(targets) == 0 {
		return fmt.Errorf("use takt agent -- COMMAND with shell %q", userShell())
	}
	root := filepath.Join(home, launcherDir)
	if runtime.GOOS != "windows" {
		for _, name := range agentCommands {
			if err := writeManaged(filepath.Join(root, name, name), shim(takt, name)); err != nil {
				return err
			}
		}
	}
	for _, p := range targets {
		if err := writeManaged(filepath.Join(root, "activate."+p.shell), shellActivation(p.shell, takt)); err != nil {
			return err
		}
		data, err := readRegular(p.path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if strings.Contains(string(data), p.line) {
			continue
		}

		if err := os.MkdirAll(filepath.Dir(p.path), 0700); err != nil {
			return err
		}
		line := p.line
		if len(data) > 0 && data[len(data)-1] != '\n' {
			line = "\n" + line
		}
		f, err := os.OpenFile(p.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(line)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func LaunchersInstalled(home string) bool {
	root := filepath.Join(home, launcherDir)
	if runtime.GOOS != "windows" {
		for _, name := range agentCommands {
			path := filepath.Join(root, name, name)
			if data, err := readRegular(path); err != nil || !managed(string(data)) {
				return false
			}
		}
	}
	targets := profiles(home, userShell())
	for _, p := range targets {
		data, _ := readRegular(p.path)
		script, _ := readRegular(filepath.Join(root, "activate."+p.shell))
		if !strings.Contains(string(data), p.line) || !managed(string(script)) || (p.shell != "ps1" && !strings.Contains(string(script), "HC_LOGIN_CAPTURE")) {
			return false
		}
	}
	return len(targets) > 0
}

func removeLaunchers(home string) []string {
	var notes []string
	root := filepath.Join(home, launcherDir)
	for _, shell := range []string{"bash", "fish", "zsh", "powershell", "sh"} {
		for _, p := range profiles(home, shell) {

			data, err := readRegular(p.path)
			if err != nil || !strings.Contains(string(data), p.line) {
				continue
			}
			rest := strings.Replace(string(data), p.line, "", 1)
			if rest == "" {
				err = os.Remove(p.path)
			} else {
				err = os.WriteFile(p.path, []byte(rest), 0600)
			}
			if err != nil {
				notes = append(notes, err.Error())
			}
		}
	}
	remove := func(path string) {
		b, err := readRegular(path)
		if err == nil && managed(string(b)) {
			if err := os.Remove(path); err != nil {
				notes = append(notes, err.Error())
			}
		}
	}
	for _, name := range agentCommands {
		remove(filepath.Join(root, name, name))
		_ = os.Remove(filepath.Join(root, name))
	}
	for _, shell := range []string{"sh", "fish", "ps1"} {
		remove(filepath.Join(root, "activate."+shell))
	}
	_ = os.Remove(root)
	return notes
}
