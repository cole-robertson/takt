package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
)

// fakeSSH is an ssh that logs each call and answers as a host would:
// FAKE_OS=linux or windows, and FAKE_UNREACHABLE=1 for a host that can't
// reach the coordinator.
const fakeSSH = `#!/bin/sh
for a in "$@"; do printf '%s\n' "$a" >>"$FAKE_LOG"; done
echo --- >>"$FAKE_LOG"
cmd=$(eval echo \${$#})
case $cmd in
  "uname -s") [ "$FAKE_OS" = windows ] && { echo "'uname' is not recognized" >&2; exit 1; }; echo Linux ;;
  powershell*PSVersion*) [ "$FAKE_OS" = windows ] && echo 5 || exit 127 ;;
  *"/version") [ -n "$FAKE_UNREACHABLE" ] && { echo "curl: (7) Failed to connect" >&2; exit 7; }; echo 0.1.0 ;;
  *) echo "Installed takt 0.1.0"; echo "takt worker: joined" ;;
esac
`

type fakeJoinClient struct {
	minted  int
	joined  bool
	lastOpt coord.JoinOptions
}

func (f *fakeJoinClient) JoinCommand(_ context.Context, o coord.JoinOptions) (coord.JoinLines, []string, error) {
	tok := "probe"
	if !o.Probe {
		f.minted++
		tok = "SECRET-TOKEN"
		f.joined = true // the install that follows joins it
	}
	f.lastOpt = o
	return coord.JoinLines{
		Sh:         "curl -fsSk --pinnedpubkey 'sha256//K=' https://coord.example:7743/install | sh -s -- --token " + tok,
		PowerShell: "iex (New-Object Net.WebClient).DownloadString('https://coord.example:7743/install.ps1');Join-Takt -Token " + tok,
	}, []string{"coord.example"}, nil
}

func (f *fakeJoinClient) Machines(context.Context) ([]model.Machine, error) {
	if !f.joined {
		return []model.Machine{{Name: "coord", Online: true}}, nil
	}
	return []model.Machine{{Name: "coord", Online: true}, {Name: "vps-1", Online: true, Cores: 4, MemTotalMB: 8192, Features: []string{"linux", "amd64", "docker"}}}, nil
}

func fakeRunner(t *testing.T, osKind string, unreachable bool) (sshRunner, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "ssh")
	if err := os.WriteFile(bin, []byte(fakeSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log")
	t.Setenv("FAKE_LOG", log)
	t.Setenv("FAKE_OS", osKind)
	if unreachable {
		t.Setenv("FAKE_UNREACHABLE", "1")
	} else {
		t.Setenv("FAKE_UNREACHABLE", "")
	}
	return sshRunner{bin: bin, host: "carmine@vps-1.example.com"}, log
}

func TestJoinOverSSH(t *testing.T) {
	r, log := fakeRunner(t, "linux", false)
	f := &fakeJoinClient{}
	var out bytes.Buffer
	if err := joinHost(context.Background(), f, r, hostShortName(r.host), coord.JoinOptions{}, &out, 5*time.Second); err != nil {
		t.Fatal(err, out.String())
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(out.String(), "vps-1 joined; it runs jobs now") || !strings.Contains(out.String(), "linux, amd64, docker") {
		t.Errorf("output: %s", out.String())
	}
	if strings.Contains(out.String(), "SECRET-TOKEN") {
		t.Error("the token was printed")
	}
	if !strings.Contains(string(calls), "--token SECRET-TOKEN --name vps-1") || f.minted != 1 {
		t.Errorf("install over ssh (%d tokens): %s", f.minted, calls)
	}
	if !strings.Contains(string(calls), "curl -fsSk --max-time 10 --pinnedpubkey 'sha256//K=' https://coord.example:7743/version") {
		t.Errorf("no reachability check: %s", calls)
	}
}

// A host that can't reach the coordinator is told why, and gets no token.
func TestJoinOverSSHUnreachable(t *testing.T) {
	r, _ := fakeRunner(t, "linux", true)
	f := &fakeJoinClient{}
	err := joinHost(context.Background(), f, r, "vps-1", coord.JoinOptions{}, &bytes.Buffer{}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "can't reach coord.example") || !strings.Contains(err.Error(), "--host") {
		t.Fatalf("unreachable: %v", err)
	}
	if f.minted != 0 {
		t.Error("a token was minted for a host that can't use it")
	}
}

// A Windows host over OpenSSH joins with the PowerShell line.
func TestJoinOverSSHWindows(t *testing.T) {
	r, log := fakeRunner(t, "windows", false)
	f := &fakeJoinClient{}
	if err := joinHost(context.Background(), f, r, "vps-1", coord.JoinOptions{NotUsed: true, Host: "coord.tail"}, &bytes.Buffer{}, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), `powershell -NoProfile -ExecutionPolicy Bypass -Command "iex`) || !strings.Contains(string(calls), "Join-Takt -Token SECRET-TOKEN -Name vps-1") {
		t.Errorf("windows install: %s", calls)
	}
	if !strings.Contains(string(calls), "curl.exe -fsSk --max-time 10 https://coord.example:7743/version") {
		t.Errorf("windows check: %s", calls)
	}
	if !f.lastOpt.NotUsed || f.lastOpt.Host != "coord.tail" {
		t.Errorf("options: %+v", f.lastOpt)
	}
}

func TestHostShortName(t *testing.T) {
	for in, want := range map[string]string{"vps-1": "vps-1", "carmine@VPS-1.example.com": "vps-1", "10.0.0.5": "10-0-0-5", "box": "box"} {
		if got := hostShortName(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
