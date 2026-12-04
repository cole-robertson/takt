package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The wizard asked "Teach your coding agents to use Takt?" and then said
// it found none. It asks only when there are agents to teach.
func TestTheWizardAsksToTeachAgentsOnlyWhenItFindsSome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())

	var out strings.Builder
	w := &wizard{out: &out, in: bufio.NewReader(strings.NewReader("n\n"))}
	w.askTeach()
	if strings.Contains(out.String(), "Teach your coding agents") || !w.teach {
		t.Fatalf("no agents here: asked %q, teach %v", out.String(), w.teach)
	}

	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	w = &wizard{out: &out, in: bufio.NewReader(strings.NewReader("n\n"))}
	w.askTeach()
	if !strings.Contains(out.String(), "Teach your coding agents") || w.teach {
		t.Fatalf("Claude Code here: asked %q, teach %v", out.String(), w.teach)
	}

	// --no-agents says no without a question, agents or not.
	out.Reset()
	w = &wizard{out: &out}
	w.answers.agents = "off"
	w.askTeach()
	if out.String() != "" || w.teach {
		t.Fatalf("--no-agents: asked %q, teach %v", out.String(), w.teach)
	}
}

// A new Windows fleet asked whether to run jobs here and whether someone
// uses the machine after its administrator step had finished: the first
// step asks them with the other questions now, and the second step
// (install-wizard --continue) takes the answers without asking again.
func TestWindowsQuestionsComeBeforeTheAdministratorStep(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	script := filepath.Join(t.TempDir(), "tasks.ps1")
	var out strings.Builder
	first := &wizard{out: &out, script: script, in: bufio.NewReader(strings.NewReader("n\ny\n"))}
	first.askBeforeContinue()
	if !strings.Contains(out.String(), "Run the fleet's jobs on this machine?") || !strings.Contains(out.String(), "Do you use this machine yourself") {
		t.Fatalf("not asked in the first step: %q", out.String())
	}

	out.Reset()
	second := &wizard{out: &out, script: script, in: bufio.NewReader(strings.NewReader(""))}
	second.loadAnswers()
	jobs, _, interactive := second.settings(true)
	if out.String() != "" {
		t.Errorf("the second step asked again: %q", out.String())
	}
	if jobs || interactive == nil || !*interactive {
		t.Errorf("answers lost: jobs %v, interactive %v", jobs, interactive)
	}
	if _, err := os.Stat(answersPath(script)); !os.IsNotExist(err) {
		t.Error("the answers file stays behind")
	}

	// The default answer ("N" on a desktop) is kept too: kept as nothing,
	// the second step asked "Do you use this machine yourself?" again,
	// after the services had started. Takt still decides.
	out.Reset()
	first = &wizard{out: &out, script: script, in: bufio.NewReader(strings.NewReader("y\n\n"))}
	first.askBeforeContinue()
	out.Reset()
	second = &wizard{out: &out, script: script, in: bufio.NewReader(strings.NewReader(""))}
	second.loadAnswers()
	jobs, _, interactive = second.settings(true)
	if out.String() != "" {
		t.Errorf("the second step asked again: %q", out.String())
	}
	if !jobs || interactive != nil {
		t.Errorf("default answer: jobs %v, interactive %v (want nil: Takt decides)", jobs, interactive)
	}

	// No script, no second step: nothing kept, and nothing read.
	none := &wizard{out: &out, yes: true}
	none.askBeforeContinue()
	none.loadAnswers()
	if none.answers.jobs != "" {
		t.Errorf("answers from nowhere: %+v", none.answers)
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
