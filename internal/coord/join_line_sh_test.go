package coord

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// shTools skips where the join line can't run: it needs a POSIX sh and
// curl.
func shTools(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the sh join line runs on Linux and macOS")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	return sh
}

// A join line whose download fails exits non-zero and says so: piped to
// sh, it printed only curl's error and exited 0, so a script went on as if
// the machine had joined. One that downloads runs the installer with the
// line's arguments, the coordinator's key pinned on an IP address.
func TestShJoinLineFailsLoudly(t *testing.T) {
	sh := shTools(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	port := serveLink(t, c)

	lines, _, err := c.joinLine(JoinOptions{Host: "127.0.0.1:1", Probe: true})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(sh, "-c", lines.Sh).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "takt: could not download the installer from https://127.0.0.1:1") {
		t.Fatalf("a failed download: %v\n%s", err, out)
	}

	// Downloaded, the installer runs with --token: on a machine it doesn't
	// support it says so and exits 1 (not "--token is missing").
	fake := t.TempDir()
	if err := os.WriteFile(filepath.Join(fake, "uname"), []byte("#!/bin/sh\necho Plan9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	lines, _, err = c.joinLine(JoinOptions{Host: "127.0.0.1:" + port, Probe: true})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, "-c", lines.Sh)
	cmd.Env = append(os.Environ(), "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err = cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 || !strings.Contains(string(out), "takt install: Plan9 isn't supported") {
		t.Fatalf("the installer: %v\n%s", err, out)
	}
}

// The installer runs nothing until its last line: a download cut short
// anywhere before it runs no command, so a half-fetched script can't half
// install.
func TestInstallerCutShortRunsNothing(t *testing.T) {
	sh := shTools(t)
	c := &Coordinator{linkPin: "sha256//x"}
	rec := httptest.NewRecorder()
	c.serveInstaller(rec, httptest.NewRequest("GET", "https://192.0.2.1:7743/install", nil))
	script := rec.Body.String()
	last := strings.LastIndex(script, "\nmain \"$@\"\n")
	if last < 0 || !strings.HasSuffix(script, "\nmain \"$@\"\n") {
		t.Fatalf("the installer doesn't end by calling main:\n%s", script[max(0, len(script)-200):])
	}
	cutShortRunsNothing(t, sh, script, last)
}

// cutShortRunsNothing runs script cut at many places before end with only
// logging fakes for commands, and fails when any ran or anything printed.
func cutShortRunsNothing(t *testing.T, sh, script string, end int) {
	t.Helper()
	fake := t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	for _, name := range []string{"uname", "curl", "id", "mkdir", "chmod", "mv", "rm", "sudo", "tr", "sed", "mktemp", "tar", "ln", "cp", "awk", "sha256sum", "shasum", "cygpath", "powershell.exe", "cat", "head"} {
		if err := os.WriteFile(filepath.Join(fake, name), []byte("#!"+sh+"\necho "+name+" >>"+log+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for cut := 0; cut <= end; cut += 23 {
		cmd := exec.Command(sh, "-c", script[:cut], "install", "--token", "x")
		cmd.Env = []string{"PATH=" + fake, "HOME=" + t.TempDir()}
		stdout, _ := cmd.Output()
		if ran, _ := os.ReadFile(log); len(ran) > 0 || len(stdout) > 0 {
			t.Fatalf("cut at %d of %d, it ran %q and printed %q; the end:\n%s", cut, len(script), ran, stdout, script[max(0, cut-120):cut])
		}
	}
}
