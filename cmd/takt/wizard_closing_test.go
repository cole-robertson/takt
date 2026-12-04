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
	if got := setUpHeadline("pc", false); got != "Takt is set up on pc." {
		t.Errorf("first job ran: %q", got)
	}
	if got := setUpHeadline("pc", true); strings.Contains(got, "set up") || !strings.Contains(got, "first job failed") || !strings.Contains(got, "takt doctor") {
		t.Errorf("first job failed: %q", got)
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
