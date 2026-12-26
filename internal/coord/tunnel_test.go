package coord

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// The coordinator keeps a machine's reverse tunnel open with its own key,
// reconnects when ssh exits, shows it on the machine's card, and closes it
// a little after takt remove.
func TestTunnelKeptOpenAndClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	// ssh: logs its arguments and exits at once, so the coordinator reconnects.
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("ssh", `echo "$*" >>`+log+"\n")
	write("ssh-keygen", `while [ $# -gt 0 ]; do [ "$1" = -f ] && f=$2; shift; done; echo private >"$f"; echo "ssh-ed25519 AAAAtest takt-tunnel" >"$f.pub"`+"\n")
	t.Setenv("TAKT_SSH", filepath.Join(bin, "ssh"))
	t.Setenv("TAKT_SSH_KEYGEN", filepath.Join(bin, "ssh-keygen"))
	oldB, oldL := tunnelBackoff, tunnelLinger
	tunnelBackoff, tunnelLinger = 50*time.Millisecond, 100*time.Millisecond
	defer func() { tunnelBackoff, tunnelLinger = oldB, oldL }()

	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.linkPort = "7743"
	key, err := c.TunnelKey()
	if err != nil || key != "ssh-ed25519 AAAAtest takt-tunnel" {
		t.Fatal(key, err)
	}
	if err := c.store.UpsertMachine(model.Machine{Name: "vps-1", OS: "linux", Online: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.AddTunnel(Tunnel{Machine: "vps-1", Host: "203.0.113.5", User: "carmine", Port: 2222, Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	if c.AddTunnel(Tunnel{Machine: "x", Host: "-oProxyCommand=evil", Remote: 1}) == nil {
		t.Error("took a host ssh would read as an option")
	}
	deadline := time.Now().Add(5 * time.Second)
	var calls []string
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(log)
		if calls = strings.Split(strings.TrimSpace(string(b)), "\n"); len(calls) >= 2 && calls[0] != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(calls) < 2 {
		t.Fatalf("ssh ran %d times; a tunnel that closes reconnects", len(calls))
	}
	for _, want := range []string{"-N", "ExitOnForwardFailure=yes", "ServerAliveInterval=15", "BatchMode=yes", "-R 127.0.0.1:17743:127.0.0.1:7743", "-p 2222", "-l carmine", "-- 203.0.113.5", "tunnel_ed25519"} {
		if !strings.Contains(calls[0], want) {
			t.Errorf("ssh %s: no %q", calls[0], want)
		}
	}

	st, _ := c.Status()
	note := ""
	for _, m := range st.Machines {
		for _, r := range m.Readiness {
			if r.What == "SSH tunnel" {
				note = r.Detail
			}
		}
	}
	if !strings.Contains(note, "reached through an SSH tunnel from") {
		t.Errorf("the card says %q", note)
	}

	if err := c.RemoveMachine("vps-1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.TunnelFor("vps-1"); !ok {
		t.Error("the tunnel closed before the worker could hear it was removed")
	}
	time.Sleep(300 * time.Millisecond)
	if _, ok := c.TunnelFor("vps-1"); ok {
		t.Error("the tunnel outlived takt remove")
	}
	b1, _ := os.ReadFile(log)
	time.Sleep(300 * time.Millisecond)
	if b2, _ := os.ReadFile(log); len(b2) != len(b1) {
		t.Error("ssh still runs after the tunnel closed")
	}
}

func TestUpdateTunnelPermissionsEndpointAndKnownHosts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	bin := t.TempDir()
	sshLog := filepath.Join(bin, "ssh.log")
	keygenLog := filepath.Join(bin, "keygen.log")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("ssh", `echo "$*" >>`+sshLog+"\n")
	write("ssh-keygen", `echo "$*" >>`+keygenLog+`; if [ "$1" = -R ]; then exit 0; fi; while [ $# -gt 0 ]; do [ "$1" = -f ] && f=$2; shift; done; echo private >"$f"; echo "ssh-ed25519 AAAAtest takt-tunnel" >"$f.pub"`+"\n")
	t.Setenv("TAKT_SSH", filepath.Join(bin, "ssh"))
	t.Setenv("TAKT_SSH_KEYGEN", filepath.Join(bin, "ssh-keygen"))
	oldB := tunnelBackoff
	tunnelBackoff = 50 * time.Millisecond
	defer func() { tunnelBackoff = oldB }()

	stateDir := t.TempDir()
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.linkPort = "7743"
	if err := c.store.UpsertMachine(model.Machine{Name: "burst", OS: "linux", Online: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.AddTunnel(Tunnel{Machine: "burst", Host: "203.0.113.5", User: "ubuntu", Port: 2201, Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "tunnel_known_hosts"), []byte("[203.0.113.5]:2201 ssh-ed25519 AAAAold\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		remote, denied bool
		want           int
	}{{true, false, 403}, {false, true, 403}, {false, false, 200}} {
		mux := http.NewServeMux()
		c.addRoutes(mux, tc.remote)
		r := httptest.NewRequest("POST", "/machines/burst/tunnel", strings.NewReader(`{"host":"203.0.113.9","port":19041}`))
		if tc.denied {
			r = r.WithContext(context.WithValue(r.Context(), powerAdminKey{}, false))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("%+v: status=%d body=%s", tc, w.Code, w.Body)
		}
	}

	got, ok := c.TunnelFor("burst")
	if !ok {
		t.Fatal("missing updated tunnel")
	}
	if got.Host != "203.0.113.9" || got.Port != 19041 || got.User != "ubuntu" || got.Remote != 17743 {
		t.Fatalf("updated tunnel = %+v, want host=203.0.113.9 port=19041 user=ubuntu remote=17743", got)
	}
	waitFor(t, "new tunnel ssh", 5*time.Second, func() bool {
		b, _ := os.ReadFile(sshLog)
		return strings.Contains(string(b), "-p 19041 -l ubuntu -- 203.0.113.9")
	})
	kb, _ := os.ReadFile(keygenLog)
	if !strings.Contains(string(kb), "-R [203.0.113.5]:2201") || !strings.Contains(string(kb), "-R [203.0.113.9]:19041") {
		t.Errorf("expected ssh-keygen -R for old and new endpoints, got:\n%s", kb)
	}

	// An endpoint still shared by another machine keeps its cached host key.
	if err := c.store.UpsertMachine(model.Machine{Name: "peer", OS: "linux", Online: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.AddTunnel(Tunnel{Machine: "peer", Host: "203.0.113.9", User: "ubuntu", Port: 19041, Remote: 17744}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keygenLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateTunnel("burst", "203.0.113.10", "", 19042); err != nil {
		t.Fatalf("update from shared endpoint: %v", err)
	}
	kb, _ = os.ReadFile(keygenLog)
	if strings.Contains(string(kb), "-R [203.0.113.9]:19041") {
		t.Errorf("cleared host key still shared by peer:\n%s", kb)
	}
	if !strings.Contains(string(kb), "-R [203.0.113.10]:19042") {
		t.Errorf("expected ssh-keygen -R for new unshared endpoint, got:\n%s", kb)
	}

	// Host-key cleanup failure aborts UpdateTunnel before saving or restarting.
	write("ssh-keygen", `if [ "$1" = -R ]; then echo "keygen failed" >&2; exit 1; fi; while [ $# -gt 0 ]; do [ "$1" = -f ] && f=$2; shift; done; echo private >"$f"; echo "ssh-ed25519 AAAAtest takt-tunnel" >"$f.pub"`+"\n")
	if _, err := c.UpdateTunnel("burst", "203.0.113.11", "", 19043); err == nil {
		t.Fatal("expected UpdateTunnel error when ssh-keygen -R fails")
	}
	got, ok = c.TunnelFor("burst")
	if !ok || got.Host != "203.0.113.10" || got.Port != 19042 {
		t.Fatalf("tunnel changed after ssh-keygen -R failure: %+v ok=%v", got, ok)
	}
	c.RemoveTunnel("burst", 0)
	c.RemoveTunnel("peer", 0)
}

// updateTunnelCoordinator is a coordinator with one joined worker, burst, and
// a fake ssh whose connections to 203.0.113.5 take a second to finish closing.
func updateTunnelCoordinator(t *testing.T) *Coordinator {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	bin := t.TempDir()
	for name, body := range map[string]string{
		// The child keeps stderr open once ssh is killed, so Wait returns late.
		"ssh":        `case "$*" in *203.0.113.5) sleep 1; exit;; esac; exec sleep 30`,
		"ssh-keygen": `[ "$1" = -R ] && exit 0; while [ $# -gt 0 ]; do [ "$1" = -f ] && f=$2; shift; done; echo private >"$f"; echo "ssh-ed25519 AAAAtest takt-tunnel" >"$f.pub"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TAKT_SSH", filepath.Join(bin, "ssh"))
	t.Setenv("TAKT_SSH_KEYGEN", filepath.Join(bin, "ssh-keygen"))
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.linkPort = "7743"
	if err := c.store.UpsertMachine(model.Machine{Name: "burst", OS: "linux", Online: true}); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestReplacedTunnelKeepsNewStatus(t *testing.T) {
	c := updateTunnelCoordinator(t)
	defer c.RemoveTunnel("burst", 0)
	if err := c.AddTunnel(Tunnel{Machine: "burst", Host: "203.0.113.5", Remote: 7743}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first tunnel", 5*time.Second, func() bool { return c.TunnelUp("burst") })
	if _, err := c.UpdateTunnel("burst", "203.0.113.9", "", 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "replacement tunnel", 5*time.Second, func() bool { return c.TunnelUp("burst") })
	time.Sleep(1500 * time.Millisecond) // the replaced ssh has finished closing
	if !c.TunnelUp("burst") {
		t.Error("the replaced tunnel marked its replacement down")
	}
}

func TestUpdateTunnelWaitsForRemoval(t *testing.T) {
	c := updateTunnelCoordinator(t)
	defer c.RemoveTunnel("burst", 0)
	c.membershipMu.Lock() // a removal is under way
	done := make(chan error, 1)
	go func() {
		_, err := c.UpdateTunnel("burst", "203.0.113.9", "", 0)
		done <- err
	}()
	time.Sleep(200 * time.Millisecond)
	err := c.store.DeleteMachine("burst")
	c.membershipMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Error("updated the tunnel of a removed machine")
	}
	if got, ok := c.TunnelFor("burst"); ok {
		t.Errorf("a removed machine has a tunnel: %+v", got)
	}
}
