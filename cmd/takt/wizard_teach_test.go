package main

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The wizard's one question is join or start: whether to teach the coding
// agents, run jobs here, or keep the machine responsive take their
// defaults, which flags change, with nothing asked.
func TestTheWizardAsksNothingButJoinOrStart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	w := &wizard{out: &out, in: bufio.NewReader(strings.NewReader("n\nn\nn\n"))}
	jobs, autoSleep, interactive := w.settings(false)
	if out.String() != "" {
		t.Errorf("asked: %q", out.String())
	}
	if !jobs || autoSleep || interactive != nil || !w.teach {
		t.Errorf("defaults: jobs %v, auto-sleep %v, interactive %v, teach %v", jobs, autoSleep, interactive, w.teach)
	}

	w = &wizard{out: &out}
	w.answers.jobs, w.answers.interactive, w.answers.agents = "off", "on", "off"
	jobs, _, interactive = w.settings(true)
	if out.String() != "" || jobs || interactive == nil || !*interactive || w.teach {
		t.Errorf("flags: asked %q, jobs %v, interactive %v, teach %v", out.String(), jobs, interactive, w.teach)
	}
}

// A machine's name is asked only when the fleet has one by that name, and
// never with --yes.
func TestRenameOnlyWhenTheNameIsTaken(t *testing.T) {
	var out strings.Builder
	w := &wizard{out: &out, in: bufio.NewReader(strings.NewReader("\n"))}
	taken := errors.New("a machine called box is in the fleet already: choose another name")
	if got := w.renameIfTaken(errors.New("connection refused"), "box", "hub"); got != "" || out.Len() != 0 {
		t.Errorf("another error: %q, said %q", got, out.String())
	}
	if got := w.renameIfTaken(taken, "box", "hub"); got != "box-2" || !strings.Contains(out.String(), "hub's fleet has a machine called box already.") {
		t.Errorf("taken: %q, said %q", got, out.String())
	}
	w = &wizard{out: &out, yes: true}
	if got := w.renameIfTaken(taken, "box", "hub"); got != "" {
		t.Errorf("--yes: %q", got)
	}
}

// On Windows a new fleet's second step (install-wizard --continue) takes
// the first step's settings, flags included, without asking.
func TestWindowsSettingsCarryToTheSecondStep(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	script := filepath.Join(t.TempDir(), "tasks.ps1")
	var out strings.Builder
	first := &wizard{out: &out, script: script}
	first.answers.jobs, first.answers.interactive = "off", "on"
	first.askBeforeContinue()
	second := &wizard{out: &out, script: script}
	second.loadAnswers()
	jobs, _, interactive := second.settings(true)
	if out.String() != "" || jobs || interactive == nil || !*interactive {
		t.Errorf("asked %q, jobs %v, interactive %v", out.String(), jobs, interactive)
	}
	if _, err := os.Stat(answersPath(script)); !os.IsNotExist(err) {
		t.Error("the answers file stays behind")
	}
	first = &wizard{out: &out, script: script}
	first.askBeforeContinue()
	second = &wizard{out: &out, script: script}
	second.loadAnswers()
	if jobs, _, interactive = second.settings(true); !jobs || interactive != nil {
		t.Errorf("defaults: jobs %v, interactive %v (want nil: Takt decides)", jobs, interactive)
	}
}

// The --user hint said nothing of how to pass it through irm ... | iex,
// which takes no flags: on Windows it gives the whole line.
func TestUserInstallHintOnWindows(t *testing.T) {
	if got := userInstallHint("windows"); !strings.Contains(got, "$env:TAKT_USER=1; irm https://takt.now/install.ps1 | iex") || strings.Contains(got, "--user") {
		t.Errorf("windows: %q", got)
	}
	if got := userInstallHint("linux"); !strings.HasPrefix(got, "--user installs Takt for you alone") {
		t.Errorf("linux: %q", got)
	}
}
