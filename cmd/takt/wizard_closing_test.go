package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// "Waiting for approval" gave no limit: the request expires, so the line
// says when.
func TestApprovalWaitSaysHowLong(t *testing.T) {
	if got := approvalWaitLine(15 * time.Minute); got != "Waiting up to 15 minutes for approval (Ctrl-C stops)..." {
		t.Fatalf("%q", got)
	}
}

// A first job that failed here means Takt isn't set up: the summary never
// opens with "set up" then, and says where to look.
func TestSetUpHeadline(t *testing.T) {
	if got := setUpHeadline("pc", false, false); got != "Takt is set up on pc." {
		t.Errorf("first job ran: %q", got)
	}
	if got := setUpHeadline("pc", true, false); strings.Contains(got, "set up") || !strings.Contains(got, "first job failed") || !strings.Contains(got, "takt doctor") {
		t.Errorf("first job failed: %q", got)
	}
}

// On Windows the summary is written before the administrator step that
// installs Git for Windows runs: the script reads what it left and says
// "set up" only when Git is there, with the fix and the restart as the
// first steps otherwise (seen: Git's install failed, the summary said
// "Takt is set up").
func TestWindowsClosingSaysWhatSetupLeft(t *testing.T) {
	var out bytes.Buffer
	script := filepath.Join(t.TempDir(), "tasks.ps1")
	w := &wizard{out: &out, script: script, scripted: true, windowsScript: true, system: true}
	w.closing(func() { w.summary("pc", "", true, false, nil) })
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.HasPrefix(s, "$takt_git = ") || !strings.Contains(s, `$takt_restart = Test-Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending'`) {
		t.Fatalf("script:\n%s", s)
	}
	var texts []string
	for _, m := range regexp.MustCompile(`FromBase64String\('([^']+)'\)`).FindAllStringSubmatch(s, -1) {
		b, _ := base64.StdEncoding.DecodeString(m[1])
		texts = append(texts, string(b))
	}
	if len(texts) != 6 {
		t.Fatalf("%d variants", len(texts))
	}
	ok, restart, noGit := texts[0], texts[1], strings.Join(strings.Fields(texts[3]), " ")
	// WSL's own step comes only where the administrator step left WSL out.
	if !strings.Contains(s, "$takt_wsl = ") || strings.Contains(restart, "wsl --update") || !strings.Contains(strings.Join(strings.Fields(texts[2]), " "), "Then run wsl --update in PowerShell as administrator") {
		t.Errorf("WSL step:\n%s\n%s", restart, texts[2])
	}
	if !strings.Contains(ok, "Takt is set up on pc.") || strings.Contains(ok, "Restart Windows") || strings.Contains(ok, "Install Git") {
		t.Errorf("all there:\n%s", ok)
	}
	if !strings.Contains(restart, "Takt is set up on pc.") || !strings.Contains(restart, "1. Restart Windows to finish") {
		t.Errorf("a restart:\n%s", restart)
	}
	if strings.Contains(noGit, "set up on") || !strings.Contains(noGit, "isn't ready: Git for Windows didn't install") ||
		!strings.Contains(noGit, "1. Install Git for Windows, which jobs get their code with: in PowerShell as") || !strings.Contains(noGit, "--source winget") {
		t.Errorf("no Git:\n%s", noGit)
	}
}

// Setup's closing words and takt doctor agree about WSL: when WSL itself
// isn't installed, the restart step says what doctor will ask for after it.
func TestWindowsRestartStepSaysWSLsOwnInstall(t *testing.T) {
	plain := strings.Join(windowsSteps(false, true, false, true), " ")
	if strings.Contains(plain, "wsl --") {
		t.Errorf("WSL installed: %q", plain)
	}
	both := strings.Join(windowsSteps(false, true, true, true), " ")
	if !strings.Contains(both, "Restart Windows to finish") || !strings.Contains(both, "Then run wsl --update in PowerShell as administrator") || strings.Count(strings.ToLower(both), "restart") != 1 {
		t.Errorf("WSL missing: %q", both)
	}
}

// On a network Windows calls Public the new coordinator can't be reached
// from other machines, and setup said so only mid-way: the summary's Next
// steps say it again, the network's name quoted. A worker joining another
// machine's fleet dials out, so it isn't told.
func TestSummarySaysAPublicNetworkAgain(t *testing.T) {
	var out bytes.Buffer
	w := &wizard{out: &out, system: true, winPublic: []string{"Network"}}
	w.summary("takt-win", "", true, false, nil)
	got := strings.Join(strings.Fields(out.String()), " ")
	if !strings.Contains(got, `1. Windows calls the network "Network" Public, so your other machines can't reach this coordinator. If it is your own, make it Private: Settings, Network & internet, its properties, Private network.`) {
		t.Errorf("new fleet:\n%s", out.String())
	}
	out.Reset()
	w.summary("takt-win", "build-box", true, false, nil)
	if strings.Contains(out.String(), "Public") {
		t.Errorf("a worker:\n%s", out.String())
	}
	if got := publicNetworkStep([]string{"Home", "Office"}); !strings.HasPrefix(got, `Windows calls the networks "Home" and "Office" Public`) || !strings.Contains(got, "make them Private") {
		t.Errorf("two: %q", got)
	}
}

// On Windows the installer runs the wizard's PowerShell after the wizard
// ends: the closing summary goes at the end of that script, after the task
// registration that stops it when it fails, never on screen before it.
func TestClosingWaitsForTheScript(t *testing.T) {
	var out bytes.Buffer
	w := &wizard{out: &out}
	w.closing(func() { w.say("Takt is set up on pc.") })
	if out.String() != "Takt is set up on pc.\n" {
		t.Errorf("without a script it says it at once: %q", out.String())
	}

	out.Reset()
	script := filepath.Join(t.TempDir(), "tasks.ps1")
	w = &wizard{out: &out, script: script}
	w.writeScript("Register-ScheduledTask -TaskName 'takt-worker' -Force | Out-Null", "worker supervise", "")
	w.closing(func() { w.say("────\n  Takt is set up on pc's machine.") })
	if out.Len() != 0 {
		t.Errorf("the summary came before the script ran: %q", out.String())
	}
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	reg := strings.Index(s, "try { & { $PSDefaultParameterValues = @{ '*:ErrorAction' = 'Stop' }; $ErrorActionPreference = 'Stop'; Register-ScheduledTask")
	m := regexp.MustCompile(`FromBase64String\('([^']+)'\)`).FindStringSubmatchIndex(s)
	if reg < 0 || m == nil || m[0] < reg {
		t.Fatalf("the script registers, then says the summary:\n%s", s)
	}
	text, _ := base64.StdEncoding.DecodeString(s[m[2]:m[3]])
	if string(text) != "────\n  Takt is set up on pc's machine." {
		t.Errorf("summary: %q", text)
	}
	if !strings.Contains(s, "registering the Scheduled Task failed") {
		t.Errorf("a failed registration doesn't stop the script:\n%s", s)
	}
}
