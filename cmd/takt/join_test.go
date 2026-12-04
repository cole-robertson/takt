package main

import (
	"bytes"
	"context"
	"net"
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
// FAKE_OS=linux or windows, FAKE_UNREACHABLE=1 for a host that can't
// reach the coordinator, and FAKE_LOCALNET=1 for a Mac whose worker macOS
// keeps off the local network.
const fakeSSH = `#!/bin/sh
for a in "$@"; do printf '%s\n' "$a" >>"$FAKE_LOG"; done
echo --- >>"$FAKE_LOG"
[ "$1" = -G ] && { printf 'hostname 203.0.113.5\nuser carmine\nport 2222\n'; exit 0; }
cmd=$(eval echo \${$#})
case $cmd in
  *"https://127.0.0.1:17743/version") echo 0.1.0 ;;
  "uname -s") [ "$FAKE_OS" = windows ] && { echo "'uname' is not recognized" >&2; exit 1; }; echo Linux ;;
  powershell*PSVersion*) [ "$FAKE_OS" = windows ] && echo 5 || exit 127 ;;
  cat*local-network-blocked*) [ -n "$FAKE_LOCALNET" ] && echo "allow takt in System Settings"; true ;;
  *"/version") case $cmd in *"${FAKE_REACHES:-no address}"*) echo 0.1.0; exit 0 ;; esac; [ -n "$FAKE_UNREACHABLE" ] && { echo "curl: (7) Failed to connect" >&2; exit 7; }; echo 0.1.0 ;;
  *) echo "Installed takt 0.1.0"; echo "takt worker: joined" ;;
esac
`

type fakeJoinClient struct {
	minted  int
	joined  bool
	lastOpt coord.JoinOptions
	tunnel  *coord.Tunnel
	// hosts, when set, are the coordinator's addresses, and a line asked
	// for one of them (Host) fetches the installer from it.
	hosts []string
}

// Remote: the coordinator elsewhere, so no firewall here is looked at.
func (f *fakeJoinClient) Remote() bool { return true }

func (f *fakeJoinClient) TunnelKey(context.Context) (string, error) {
	return "ssh-ed25519 AAAAC3NzaFAKE takt-tunnel", nil
}

func (f *fakeJoinClient) AddTunnel(_ context.Context, t coord.Tunnel) error {
	f.tunnel = &t
	return nil
}

func (f *fakeJoinClient) JoinCommand(_ context.Context, o coord.JoinOptions) (coord.JoinLines, []string, error) {
	tok := "probe"
	if !o.Probe {
		f.minted++
		tok = "SECRET-TOKEN"
		f.joined = true // the install that follows joins it
	}
	f.lastOpt = o
	base, hosts := "coord.example", []string{"coord.example"}
	if f.hosts != nil {
		base, hosts = f.hosts[0], f.hosts
		if o.Host != "" {
			base = o.Host
		}
	}
	return coord.JoinLines{
		Sh:         "curl -fsSk --pinnedpubkey 'sha256//K=' https://" + base + ":7743/install | sh -s -- --token " + tok,
		PowerShell: "iex (New-Object Net.WebClient).DownloadString('https://" + base + ":7743/install.ps1');Join-Takt -Token " + tok,
	}, hosts, nil
}

func (f *fakeJoinClient) Machines(context.Context) ([]model.Machine, error) {
	if !f.joined {
		return []model.Machine{{Name: "coord", Online: true}}, nil
	}
	return []model.Machine{{Name: "coord", Online: true}, {Name: "vps-1", Online: true, Cores: 4, MemTotalMB: 2970, Features: []string{"linux", "amd64", "docker"}}}, nil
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

// takt join ends with what the machine can run: postgres it offers through
// Docker says so, so a fresh machine without Postgres doesn't look wrong.
func TestCanRunList(t *testing.T) {
	if got := canRunList([]string{"linux", "amd64", "docker", "postgres"}); got != "linux, amd64, docker, postgres (in Docker, for jobs that ask for it)" {
		t.Errorf("with Docker: %q", got)
	}
	if got := canRunList([]string{"linux", "postgres"}); got != "linux, postgres" {
		t.Errorf("Postgres installed: %q", got)
	}
}

func TestJoinOverSSH(t *testing.T) {
	r, log := fakeRunner(t, "linux", false)
	f := &fakeJoinClient{}
	var out bytes.Buffer
	if err := joinHost(context.Background(), f, r, hostShortName(r.host), coord.JoinOptions{}, &out, 5*time.Second); err != nil {
		t.Fatal(err, out.String())
	}
	calls, _ := os.ReadFile(log)
	// Its size as takt status shows it (2.9 GB, not 2 GB).
	if !strings.Contains(out.String(), "vps-1 joined; it runs jobs now") || !strings.Contains(out.String(), "linux, amd64, docker (4 cores, 2.9 GB)") {
		t.Errorf("output: %s", out.String())
	}
	// The installer there says when sudo asks for a password: once.
	if strings.Contains(out.String(), "password") {
		t.Errorf("takt join speaks for sudo too: %s", out.String())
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
	// Every remote step runs ssh quietly: its "Connection to ... closed."
	// never lands between Takt's lines.
	for _, call := range strings.Split(strings.TrimSuffix(string(calls), "---\n"), "---\n") {
		if !strings.HasPrefix(call, "-G\n") && !strings.HasPrefix(call, "-oLogLevel=ERROR\n") && !strings.HasPrefix(call, "-t\n-oLogLevel=ERROR\n") {
			t.Errorf("ssh run without -oLogLevel=ERROR:\n%s", call)
		}
	}
}

// A host that can't reach the coordinator is told why, and gets no token.
func TestJoinOverSSHUnreachable(t *testing.T) {
	r, _ := fakeRunner(t, "linux", true)
	f := &fakeJoinClient{}
	err := joinHost(context.Background(), f, r, "vps-1", coord.JoinOptions{}, &bytes.Buffer{}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "can't reach coord.example") || !strings.Contains(err.Error(), "--host") || !strings.Contains(err.Error(), "check the coordinator's firewall allows TCP 7743") {
		t.Fatalf("unreachable: %v", err)
	}
	if f.minted != 0 {
		t.Error("a token was minted for a host that can't use it")
	}
}

// A host that doesn't reach the coordinator's LAN address (it is on the
// tailnet, say) joins through the first other address it reaches.
func TestJoinOverSSHTriesTheOtherAddresses(t *testing.T) {
	r, log := fakeRunner(t, "linux", true)
	t.Setenv("FAKE_REACHES", "https://coord.tail.example:7743/")
	f := &fakeJoinClient{hosts: []string{"192.168.1.20", "coord.local", "coord.tail.example", "100.64.0.7"}}
	var out bytes.Buffer
	if err := joinHost(context.Background(), f, r, "vps-1", coord.JoinOptions{}, &out, 5*time.Second); err != nil {
		t.Fatal(err, out.String())
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "https://coord.tail.example:7743/install | sh -s -- --token SECRET-TOKEN --name vps-1") || f.minted != 1 {
		t.Errorf("install (%d tokens): %s", f.minted, calls)
	}
	if strings.Contains(string(calls), "100.64.0.7") {
		t.Errorf("kept trying after an address worked: %s", calls)
	}
	if !strings.Contains(out.String(), "trying https://coord.local:7743") || !strings.Contains(out.String(), "vps-1 joined") {
		t.Errorf("output: %s", out.String())
	}
}

// A Windows host over OpenSSH joins with the PowerShell line.
func TestJoinOverSSHWindows(t *testing.T) {
	r, log := fakeRunner(t, "windows", false)
	f := &fakeJoinClient{}
	r.perUser = true
	if err := joinHost(context.Background(), f, r, "vps-1", coord.JoinOptions{NotUsed: true, Host: "coord.tail"}, &bytes.Buffer{}, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), `powershell -NoProfile -ExecutionPolicy Bypass -Command "iex`) || !strings.Contains(string(calls), "Join-Takt -Token SECRET-TOKEN -Name vps-1 -User") {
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

// A host that can't reach the coordinator joins through a reverse SSH
// tunnel: the coordinator's key goes on it, allowed only to listen there,
// the coordinator keeps the tunnel open to the address ssh -G resolved,
// and the worker dials the tunnel's end.
func TestJoinThroughTunnel(t *testing.T) {
	r, log := fakeRunner(t, "linux", true)
	r.tunnel, r.tunnelPort = true, 17743
	f := &fakeJoinClient{}
	var out bytes.Buffer
	if err := joinHost(context.Background(), f, r, "vps-1", coord.JoinOptions{}, &out, 5*time.Second); err != nil {
		t.Fatal(err, out.String())
	}
	if f.tunnel == nil || f.tunnel.Host != "203.0.113.5" || f.tunnel.User != "carmine" || f.tunnel.Port != 2222 || f.tunnel.Remote != 17743 || f.tunnel.Machine != "vps-1" {
		t.Fatalf("tunnel: %+v", f.tunnel)
	}
	if f.lastOpt.Host != "127.0.0.1:17743" {
		t.Errorf("the worker dials %q", f.lastOpt.Host)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), `restrict,port-forwarding,permitlisten="127.0.0.1:17743",command="/bin/false" ssh-ed25519 AAAAC3NzaFAKE takt-tunnel`) {
		t.Errorf("authorized_keys line: %s", calls)
	}
	if strings.Contains(string(calls), "coord.example:7743/version") {
		t.Errorf("--tunnel still checked the direct address: %s", calls)
	}
	if !strings.Contains(out.String(), "vps-1 joined; it runs jobs now") {
		t.Errorf("output: %s", out.String())
	}
}

// offlineJoinClient's new machine never comes online.
type offlineJoinClient struct{ fakeJoinClient }

func (f *offlineJoinClient) Machines(context.Context) ([]model.Machine, error) {
	return []model.Machine{{Name: "coord", Online: true}}, nil
}

// A Mac whose worker macOS keeps off the local network: takt join says
// what to allow there, instead of only that it never came online.
func TestJoinOverSSHLocalNetworkBlocked(t *testing.T) {
	r, _ := fakeRunner(t, "linux", false)
	f := &offlineJoinClient{}
	err := joinHost(context.Background(), f, r, "mac-1", coord.JoinOptions{}, &bytes.Buffer{}, time.Second)
	if err == nil || strings.Contains(err.Error(), "Local Network") || !strings.Contains(err.Error(), "hasn't come online") {
		t.Fatalf("a host that never connects: %v", err)
	}
	t.Setenv("FAKE_LOCALNET", "1")
	err = joinHost(context.Background(), f, r, "mac-1", coord.JoinOptions{}, &bytes.Buffer{}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "System Settings > Privacy & Security > Local Network") {
		t.Fatalf("blocked: %v", err)
	}
}

// A host with no SSH server: takt join says how to join it without SSH,
// and for one that answers where a stock Windows PC does, says it looks
// like Windows and gives the PowerShell join line's command.
func TestJoinWithoutSSH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	smb, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer smb.Close()
	_, port, _ := net.SplitHostPort(smb.Addr().String())
	saved := windowsPorts
	defer func() { windowsPorts = saved }()
	dir := t.TempDir()
	bin := filepath.Join(dir, "ssh")
	script := "#!/bin/sh\n[ \"$1\" = -G ] && { printf 'hostname 127.0.0.1\\nport 22\\n'; exit 0; }\necho 'ssh: connect to host pc port 22: Connection refused' >&2\nexit 255\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := sshRunner{bin: bin, host: "pc"}

	windowsPorts = []string{port}
	_, err = remoteOS(context.Background(), r)
	if err == nil || !strings.Contains(err.Error(), "looks like a Windows PC") || !strings.Contains(err.Error(), "takt join-command --windows here, and paste the line it prints into PowerShell on pc") {
		t.Errorf("a Windows PC: %v", err)
	}

	smb.Close()
	_, err = remoteOS(context.Background(), r)
	if err == nil || strings.Contains(err.Error(), "Windows PC,") || !strings.Contains(err.Error(), "No SSH there? Run takt join-command here") || !strings.Contains(err.Error(), "Connection refused") {
		t.Errorf("another host: %v", err)
	}
}
