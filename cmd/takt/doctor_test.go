package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/install"
	"takt.now/takt/internal/model"
)

// takt doctor marks each check, gives each problem its fix on the next
// line, and counts problems and warnings.
func TestWriteDoctor(t *testing.T) {
	r := doctorReport{Machine: "build-box", Project: "webapp", Problems: 1, Warnings: 1, Checks: []check{
		{Section: "machine", Status: checkOK, Message: "Worker connected and ready for jobs"},
		{Section: "machine", Status: checkProblem, Message: "docker: the takt account can't use Docker", Fix: "sudo usermod -aG docker takt"},
		{Section: "agents", Status: checkWarning, Message: "Codex: skill outdated, MCP server, hook", Fix: "takt agents setup"},
		{Section: "project", Status: checkOK, Message: "Image: .devcontainer/devcontainer.json"},
	}}
	var b strings.Builder
	writeDoctor(&b, r)
	want := `This machine (build-box)
  ✓ Worker connected and ready for jobs
  ✗ docker: the takt account can't use Docker
      sudo usermod -aG docker takt

Coding agents
  ! Codex: skill outdated, MCP server, hook
      takt agents setup

This project (webapp)
  ✓ Image: .devcontainer/devcontainer.json

1 problem, 1 warning.
`
	if b.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

// A Mac downloading its VM images right after install is getting ready,
// not broken: those notes aren't problems, so takt doctor exits 0, and
// what needs a fix still is one.
func TestDoctorGettingReady(t *testing.T) {
	got := readinessChecks([]model.ReadyItem{
		{What: "Linux VM image", Detail: "downloading 28% of 3.1 GB", Percent: 28, Blocking: true},
		{What: "macOS image", Detail: "waiting to download", Blocking: true},
		{What: "git", Detail: "isn't installed", Fix: "xcode-select --install", Blocking: true},
	})
	if len(got) != 3 || got[0].Status != checkGettingReady || got[1].Status != checkGettingReady || got[2].Status != checkProblem {
		t.Fatalf("%+v", got)
	}
	r := doctorReport{Machine: "mac", Checks: got[:2], GettingReady: 2}
	var b strings.Builder
	writeDoctor(&b, r)
	for _, want := range []string{"  … Getting ready: Linux VM image: downloading 28% of 3.1 GB\n", "Nothing to fix. This machine is still getting ready"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "✗") || strings.Contains(b.String(), "problem") {
		t.Errorf("downloads read as problems:\n%s", b.String())
	}
}

// A Windows machine whose Linux VM couldn't set itself up is a problem,
// with the reason, though Takt tries again by itself: doctor said
// "Everything is in order." after a first container job was lost to it.
func TestDoctorLinuxVMSetupFailed(t *testing.T) {
	got := readinessChecks([]model.ReadyItem{
		{What: "Linux VM", Detail: model.SetupFailed + "installing takt 0.1.0 in the distro: no space; Takt tries again in 9 min, or when takt doctor runs", Blocking: true},
		{What: "Linux VM", Detail: "setting up WSL 2 distro takt-linux (once, a few minutes)", Blocking: true},
	})
	if len(got) != 2 || got[0].Status != checkProblem || got[1].Status != checkGettingReady {
		t.Fatalf("%+v", got)
	}
	if got[0].Message != "Linux VM: couldn't set itself up: installing takt 0.1.0 in the distro: no space; Takt tries again in 9 min, or when takt doctor runs" {
		t.Errorf("%q", got[0].Message)
	}
}

// On a whole-machine Windows install the distro is Takt's account's, and
// wsl -l -v in the person's own window lists none: doctor's Linux VM line
// says so, where it has no fix of its own to show.
func TestDoctorSaysWhoseTheWSLDistroIs(t *testing.T) {
	items := []model.ReadyItem{
		{What: "Linux VM", Detail: model.SetupFailed + "x; Takt tries again in 9 min, or when takt doctor runs", Blocking: true},
		{What: "Linux VM", Detail: "WSL isn't installed", Fix: "wsl --install --no-distribution", Blocking: true},
		{What: "Windows image", Detail: "downloading", Blocking: false},
	}
	got := wslListNote(readinessChecks(items), true)
	if got[0].Fix != wslDistroNote || got[1].Fix != "wsl --install --no-distribution" || got[2].Fix != "" {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(wslDistroNote, "wsl -l -v in your own window doesn't list it") {
		t.Errorf("%q", wslDistroNote)
	}
	if got := wslListNote(readinessChecks(items), false); got[0].Fix != "" {
		t.Errorf("per-user install: %+v", got[0])
	}
}

// A Mac whose worker macOS keeps off the local network says so, with
// what to allow.
func TestDoctorLocalNetwork(t *testing.T) {
	if got := localNetworkChecks(); got != nil {
		t.Fatalf("no marker: %+v", got)
	}
	defer func(f func() string) { localNetworkNote = f }(localNetworkNote)
	localNetworkNote = func() string { return "macOS keeps takt off the local network" }
	got := localNetworkChecks()
	if len(got) != 1 || got[0].Status != checkProblem {
		t.Errorf("%+v", got)
	}
}

// Each agent's skill reads current, outdated or missing, as takt skill
// status reads it, and an agent without Takt's hooks is a problem with the
// command that adds them.
func TestAgentChecks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", t.TempDir()) // no agent binaries
	if got := agentChecks(home, ""); len(got) != 1 || got[0].Status != checkInfo {
		t.Fatalf("no agents: %+v", got)
	}
	skill := filepath.Join(home, install.SkillTargets["claude"], "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte(install.EmbeddedSkillMarkdown+"\nAn older line.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := agentChecks(home, "")
	if got[0].Status != checkProblem || !strings.Contains(got[0].Message, "skill outdated") || !strings.Contains(got[0].Message, "no hooks") || got[0].Fix != "takt skill install --agents claude" {
		t.Errorf("%+v", got[0])
	}
	_ = os.WriteFile(skill, []byte(install.SkillMarkdown()), 0o644)
	if got := agentChecks(home, ""); !strings.Contains(got[0].Message, "skill current") {
		t.Errorf("%+v", got[0])
	}
}

// Outside a git repository, the project section says so and nothing more.
func TestProjectChecksOutsideAProject(t *testing.T) {
	project, got := projectChecks(t.TempDir())
	if project != "" || len(got) != 1 || got[0].Status != checkInfo {
		t.Errorf("%q %+v", project, got)
	}
}

// A coordinator with no git takes no project's snapshot, so every project
// job fails while its machines look ready: doctor calls it a problem, and
// status says it under the machines, each with what installs it.
func TestCoordinatorWithoutGit(t *testing.T) {
	if _, ok := coordinatorGitCheck(model.StatusSummary{}); ok {
		t.Error("a coordinator with git got a check")
	}
	fix := "in PowerShell as administrator: winget install --id Git.Git -e --scope machine --source winget"
	st := model.StatusSummary{CoordinatorGitFix: "install Git for Windows (" + fix + "), then open a new window"}
	c, ok := coordinatorGitCheck(st)
	if !ok || c.Status != checkProblem || !strings.Contains(c.Fix, fix) || !strings.Contains(c.Message, "no git") {
		t.Errorf("%+v", c)
	}
	var b strings.Builder
	writeStatus(&b, st, model.Caller{}, time.Now(), false)
	if !strings.Contains(b.String(), "! The coordinator has no git, so no job from a project starts: install Git for Windows") {
		t.Errorf("status:\n%s", b.String())
	}
}
