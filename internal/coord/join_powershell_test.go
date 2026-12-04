package coord

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// A Windows join line whose download fails stops with one error of Takt's
// and exit code 1: it went on to "Join-Takt is not recognized" and exited
// 0. Runs where PowerShell is.
func TestPowerShellJoinLineFailsLoudly(t *testing.T) {
	line := powerShellJoinLine("https://127.0.0.1:1", "AAAA", "x", "probe")
	t.Logf("line: %s", line)
	ps, err := exec.LookPath("powershell")
	if err != nil {
		if ps, err = exec.LookPath("pwsh"); err != nil {
			t.Skip("no PowerShell")
		}
	}
	out, err := exec.Command(ps, "-NoProfile", "-Command", line).CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 || !strings.Contains(string(out), "takt: could not load the installer from https://127.0.0.1:1") || strings.Contains(string(out), "not recognized") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The Windows join line checks the coordinator's key itself (PowerShell
// 5.1 has no --pinnedpubkey): the key prefix it gets plus the key .NET
// hands it must hash to the same pin curl checks.
func TestWindowsJoinLinePinsTheCoordinatorsKey(t *testing.T) {
	t.Setenv("TAKT_LINK_HOST", "coord.example")
	cert, pin, err := link.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Coordinator{linkCert: cert, linkPin: pin, linkPort: "7743", tokens: &tokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}}

	prefix, hash, ok := keyPinParts(cert.Leaf)
	if !ok {
		t.Fatal("no pin parts")
	}
	raw, _ := base64.StdEncoding.DecodeString(prefix)
	pub, err := cert.Leaf.PublicKey.(*ecdsa.PublicKey).Bytes() // what .NET's EncodedKeyValue holds
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(append(raw, pub...))
	if got := "sha256//" + base64.StdEncoding.EncodeToString(sum[:]); got != pin || "sha256//"+hash != pin {
		t.Fatalf("pin %s, from parts %s (hash %s)", pin, got, hash)
	}

	lines, tok, err := c.joinLine(JoinOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lines.Sh, tok) || !strings.HasSuffix(lines.PowerShell, "Join-Takt -Token "+tok) {
		t.Fatalf("the lines don't share the token:\n%s\n%s", lines.Sh, lines.PowerShell)
	}
	// It runs as powershell -Command "<line>" from cmd too.
	if strings.ContainsAny(lines.PowerShell, "\"\n") {
		t.Fatalf("the line has a double quote or a newline: %s", lines.PowerShell)
	}
	for _, want := range []string{"'" + prefix + "'", "-eq '" + hash + "'", "https://coord.example:7743/install.ps1"} {
		if !strings.Contains(lines.PowerShell, want) {
			t.Fatalf("no %s in %s", want, lines.PowerShell)
		}
	}

	rec := httptest.NewRecorder()
	c.serveInstallerPS1(rec, httptest.NewRequest("GET", "https://coord.example:7743/install.ps1", nil))
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "[[") || !strings.Contains(body, "function Join-Takt") {
		t.Fatalf("%d\n%s", rec.Code, body)
	}
	// The installer, PowerShell, registers the task and writes its removal:
	// takt.exe writes no program and no task (Defender quarantines one that does).
	for _, want := range []string{"$url = 'https://coord.example:7743'", "$pin = '" + pin + "'", "FromBase64String('" + prefix + "')", "$keyHash = '" + hash + "'", "'--token', $Token",
		"/bin/$($pair[0])", "'takt-worker-windows-amd64.exe'", "Register-ScheduledTask -TaskName $task", "-RunLevel Limited", "Unregister-ScheduledTask -TaskName 'takt-worker'", "'uninstall.ps1'", "(Join-Path $dir 'current')", "'takt-" + model.BuildVersion + ".exe'", "SetSecurityDescriptor(\"$dacl(A;;FA;;;$sid)\", 0)"} {
		if !strings.Contains(body, want) {
			t.Fatalf("no %s in the installer", want)
		}
	}
	if strings.Contains(body, "—") {
		t.Fatal("an em dash in the installer")
	}
	// Its administrator step is the one the installer uses: no hidden
	// window, a note that the prompt may be behind this one, a time limit.
	for _, want := range []string{"if ($takt_admin) { Invoke-Expression $cmd } else {", "' + $cmd + '", "it may be behind this window", "nobody approved the administrator prompt within 5 minutes", "add -User at its end"} {
		if !strings.Contains(body, want) {
			t.Errorf("the join line's administrator step lacks %q", want)
		}
	}
	if strings.Contains(body, "WindowStyle Hidden -ArgumentList '-NoProfile'") || strings.Contains(body, "RunAs -Wait") {
		t.Error("the join line still asks from a hidden window, with no time limit")
	}
}
