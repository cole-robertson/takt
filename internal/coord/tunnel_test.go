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

func TestStartTunnelsPrunesRemovedMachines(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	bin := t.TempDir()
	log1 := filepath.Join(bin, "log1")
	log2 := filepath.Join(bin, "log2")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("ssh1", `echo "$*" >>`+log1+"\n")
	write("ssh2", `echo "$*" >>`+log2+"\n")
	write("ssh-keygen", `while [ $# -gt 0 ]; do [ "$1" = -f ] && f=$2; shift; done; echo private >"$f"; echo "ssh-ed25519 AAAAtest takt-tunnel" >"$f.pub"`+"\n")
	t.Setenv("TAKT_SSH", filepath.Join(bin, "ssh1"))
	t.Setenv("TAKT_SSH_KEYGEN", filepath.Join(bin, "ssh-keygen"))
	oldB, oldL := tunnelBackoff, tunnelLinger
	tunnelBackoff, tunnelLinger = 50*time.Millisecond, time.Hour
	defer func() { tunnelBackoff, tunnelLinger = oldB, oldL }()

	stateDir := t.TempDir()
	c1, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	c1.linkPort = "7743"
	for _, name := range []string{"kept", "lingering", "expired"} {
		if err := c1.store.UpsertMachine(model.Machine{Name: name, OS: "linux", Online: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c1.AddTunnel(Tunnel{Machine: "kept", Host: "203.0.113.10", Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	// pending has not joined yet (no machine record in store, fresh AddedAt).
	if err := c1.AddTunnel(Tunnel{Machine: "pending", Host: "203.0.113.11", Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	if err := c1.AddTunnel(Tunnel{Machine: "lingering", Host: "203.0.113.12", Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	if err := c1.AddTunnel(Tunnel{Machine: "expired", Host: "203.0.113.13", Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	// Remove "lingering" (RemoveAt in the future) and "expired" (RemoveAt in the past),
	// and write a legacy revoked orphan entry (revoked token, no RemoveAt, no machine row).
	if err := c1.RemoveMachine("lingering"); err != nil {
		t.Fatal(err)
	}
	if err := c1.RemoveMachine("expired"); err != nil {
		t.Fatal(err)
	}
	// Simulate a same-name rejoin before a new join token is minted: the old
	// token for "rejoin" is revoked, then AddTunnel records a fresh tunnel.
	c1.tokens.mu.Lock()
	toks := c1.tokens.load()
	toks = append(toks,
		joinToken{Hash: "legacy-revoked-hash", Machine: "legacy-orphan", Created: time.Now().UTC().Add(-time.Hour), Revoked: true},
		joinToken{Hash: "rejoin-revoked-hash", Machine: "rejoin", Created: time.Now().UTC().Add(-time.Hour), Revoked: true},
	)
	if err := c1.tokens.save(toks); err != nil {
		c1.tokens.mu.Unlock()
		t.Fatal(err)
	}
	c1.tokens.mu.Unlock()
	if err := c1.AddTunnel(Tunnel{Machine: "rejoin", Host: "203.0.113.16", Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	c1.tunnels.mu.Lock()
	for m, timer := range c1.tunnels.linger {
		timer.Stop()
		delete(c1.tunnels.linger, m)
	}
	for m, cancel := range c1.tunnels.running {
		cancel()
		delete(c1.tunnels.running, m)
	}
	ts := c1.loadTunnels()
	for i := range ts {
		if ts[i].Machine == "expired" {
			ts[i].RemoveAt = time.Now().UTC().Add(-time.Minute)
		}
	}
	// Also verify a legacy pending join (no RemoveAt, no revoked token) is preserved.
	ts = append(ts,
		Tunnel{Machine: "legacy-orphan", Host: "203.0.113.14", Remote: 17743},
		Tunnel{Machine: "legacy-pending", Host: "203.0.113.15", Remote: 17743},
	)
	if err := c1.saveTunnels(ts); err != nil {
		c1.tunnels.mu.Unlock()
		t.Fatal(err)
	}
	c1.tunnels.mu.Unlock()
	c1.Close()

	// Use an isolated ssh binary/log for c2 so exiting c1 processes cannot pollute c2.
	t.Setenv("TAKT_SSH", filepath.Join(bin, "ssh2"))
	c2, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.linkPort = "7743"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var restored []func()
	c2.tunnels.afterFunc = func(d time.Duration, fn func()) *time.Timer {
		restored = append(restored, fn)
		return time.NewTimer(time.Hour)
	}
	c2.StartTunnels(ctx)

	if _, ok := c2.TunnelFor("expired"); ok {
		t.Error("StartTunnels kept a tunnel whose RemoveAt had already expired")
	}
	if _, ok := c2.TunnelFor("legacy-orphan"); ok {
		t.Error("StartTunnels kept a legacy revoked orphan tunnel")
	}
	if _, ok := c2.TunnelFor("kept"); !ok {
		t.Error("StartTunnels dropped a live machine's tunnel")
	}
	if _, ok := c2.TunnelFor("pending"); !ok {
		t.Error("StartTunnels dropped a pending join tunnel")
	}
	if _, ok := c2.TunnelFor("legacy-pending"); !ok {
		t.Error("StartTunnels dropped a pending join tunnel without AddedAt")
	}
	if _, ok := c2.TunnelFor("rejoin"); !ok {
		t.Error("StartTunnels dropped a same-name rejoin tunnel before token minting")
	}
	if _, ok := c2.TunnelFor("lingering"); !ok {
		t.Error("StartTunnels dropped a mid-linger tunnel before RemoveAt")
	}
	waitFor(t, "kept and pending ssh", 5*time.Second, func() bool {
		b, _ := os.ReadFile(log2)
		s := string(b)
		return strings.Contains(s, "203.0.113.10") && strings.Contains(s, "203.0.113.11") && strings.Contains(s, "203.0.113.15") && strings.Contains(s, "203.0.113.16")
	})
	if b, _ := os.ReadFile(log2); strings.Contains(string(b), "203.0.113.13") || strings.Contains(string(b), "203.0.113.14") {
		t.Errorf("StartTunnels started ssh for pruned tunnels: %s", b)
	}
	// Mid-linger tunnel finishes removing itself once its restored timer fires.
	if len(restored) != 1 {
		t.Fatalf("expected 1 restored removal callback, got %d", len(restored))
	}
	restored[0]()
	if _, ok := c2.TunnelFor("lingering"); ok {
		t.Error("restored removal callback did not remove the mid-linger tunnel")
	}
}

func TestAddTunnelCancelsPendingRemoveLinger(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	bin := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("ssh", "sleep 5\n")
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
	// Capture the actual production callbacks scheduled by scheduleRemoveLocked
	// so we can invoke a stale callback deterministically after AddTunnel.
	var scheduled []func()
	c.tunnels.afterFunc = func(d time.Duration, fn func()) *time.Timer {
		scheduled = append(scheduled, fn)
		return time.NewTimer(time.Hour)
	}
	if err := c.AddTunnel(Tunnel{Machine: "vps-1", Host: "203.0.113.5", Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	if !c.RemoveTunnel("vps-1", time.Hour) {
		t.Fatal("RemoveTunnel returned false")
	}
	if len(scheduled) != 1 {
		t.Fatalf("expected 1 scheduled removal callback, got %d", len(scheduled))
	}
	staleCallback := scheduled[0]

	if err := c.AddTunnel(Tunnel{Machine: "vps-1", Host: "203.0.113.6", Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	// Run the actual stale production callback captured before AddTunnel.
	staleCallback()
	got, ok := c.TunnelFor("vps-1")
	if !ok || got.Host != "203.0.113.6" || !got.RemoveAt.IsZero() {
		t.Fatalf("stale removal callback affected the replaced tunnel: ok=%v got=%+v", ok, got)
	}

	// Verify a non-stale scheduled callback removes a non-replaced tunnel cleanly.
	if !c.RemoveTunnel("vps-1", time.Hour) {
		t.Fatal("second RemoveTunnel returned false")
	}
	if len(scheduled) != 2 {
		t.Fatalf("expected 2 scheduled removal callbacks, got %d", len(scheduled))
	}
	scheduled[1]()
	if _, ok := c.TunnelFor("vps-1"); ok {
		t.Fatal("active removal callback did not remove the tunnel")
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

	// A host name's case makes no other endpoint.
	if tunnelEndpointKey("VPS.example.com", 0) != tunnelEndpointKey("vps.example.com", 22) {
		t.Error("the same host in capitals counts as another endpoint")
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

func TestTunnelPausesOnSleepAndResumesOnWake(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	bin := t.TempDir()
	sshLog := filepath.Join(bin, "ssh.log")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("ssh", `echo "$*" >>`+sshLog+"\n")
	write("ssh-keygen", `while [ $# -gt 0 ]; do [ "$1" = -f ] && f=$2; shift; done; echo private >"$f"; echo "ssh-ed25519 AAAAtest takt-tunnel" >"$f.pub"`+"\n")
	t.Setenv("TAKT_SSH", filepath.Join(bin, "ssh"))
	t.Setenv("TAKT_SSH_KEYGEN", filepath.Join(bin, "ssh-keygen"))
	oldB, oldL := tunnelBackoff, tunnelLinger
	tunnelBackoff, tunnelLinger = 50*time.Millisecond, 100*time.Millisecond
	defer func() { tunnelBackoff, tunnelLinger = oldB, oldL }()

	stateDir := t.TempDir()
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	serveLink(t, c)
	_, token, err := c.joinLine(JoinOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.probeFn = idleProbe
	if err := c.store.UpsertMachine(model.Machine{Name: "burst", OS: "linux", Cores: 8, MemTotalMB: 16000, MemAvailMB: 15000}); err != nil {
		t.Fatal(err)
	}
	if err := c.setPowerCommands("burst", powerCommands{Wake: "true", Sleep: "true"}); err != nil {
		t.Fatal(err)
	}
	joinWith(t, c, "burst", token)
	waitFor(t, "online", 5*time.Second, func() bool { cur, _, _ := c.store.GetMachine("burst"); return cur.Online })

	if err := c.AddTunnel(Tunnel{Machine: "burst", Host: "203.0.113.5", User: "takt", Port: 2222, Remote: 17743}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "initial tunnel ssh", 5*time.Second, func() bool {
		b, _ := os.ReadFile(sshLog)
		return strings.Contains(string(b), "203.0.113.5")
	})

	if err := c.Sleep("burst"); err != nil {
		t.Fatal(err)
	}
	// Give any in-flight fake ssh invocation time to exit, then confirm retries stop.
	time.Sleep(100 * time.Millisecond)
	b1, _ := os.ReadFile(sshLog)
	time.Sleep(250 * time.Millisecond)
	if b2, _ := os.ReadFile(sshLog); len(b2) != len(b1) {
		t.Error("ssh kept reconnecting while the machine was asleep")
	}
	if _, ok := c.TunnelFor("burst"); !ok {
		t.Error("sleeping dropped the recorded tunnel instead of pausing it")
	}
	st, err := c.Status()
	if err != nil {
		t.Fatal(err)
	}
	tunnelNote := ""
	for _, m := range st.Machines {
		if m.Name == "burst" {
			for _, r := range m.Readiness {
				if r.What == "SSH tunnel" {
					tunnelNote = r.Detail
				}
			}
		}
	}
	if !strings.Contains(tunnelNote, "paused while asleep") || strings.Contains(tunnelNote, "reconnecting") {
		t.Errorf("paused tunnel card says %q, want paused while asleep", tunnelNote)
	}
	c.Close()

	// A restarted coordinator skips tunnels for command-power machines that are asleep.
	sshLog2 := filepath.Join(bin, "ssh2.log")
	write("ssh2", `echo "$*" >>`+sshLog2+"\n")
	t.Setenv("TAKT_SSH", filepath.Join(bin, "ssh2"))
	c2, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	serveLink(t, c2)
	c2.probeFn = idleProbe
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c2.StartTunnels(ctx)
	time.Sleep(200 * time.Millisecond)
	if b, _ := os.ReadFile(sshLog2); len(b) != 0 {
		t.Errorf("StartTunnels started ssh for a sleeping machine: %s", b)
	}

	// Waking the machine resumes its tunnel, and a wake nobody answered in
	// time leaves it open: the machine may still be starting.
	wakeCtx, wakeCancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer wakeCancel()
	if _, err := c2.Wake(wakeCtx, "burst"); err == nil {
		t.Fatal("expected Wake to time out without a reconnecting worker")
	}
	if b, _ := os.ReadFile(sshLog2); !strings.Contains(string(b), "203.0.113.5") {
		t.Errorf("Wake did not resume the tunnel: %s", b)
	}
	if !c2.TunnelRunning("burst") {
		t.Error("a machine that starts late has no tunnel to connect through")
	}

	// So does a failed wake command: the machine may be started by hand.
	c2.PauseTunnel("burst")
	if err := c2.setPowerCommands("burst", powerCommands{Wake: "false", Sleep: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Wake(context.Background(), "burst"); err == nil {
		t.Fatal("the wake command failed, but Wake didn't")
	}
	if !c2.TunnelRunning("burst") {
		t.Error("a failed wake command left the tunnel paused")
	}

	// The worker saying it is awake opens a paused tunnel, and a pause that
	// comes after it leaves the tunnel alone.
	c2.PauseTunnel("burst")
	c2.setAsleep("burst", false, time.Now())
	if !c2.TunnelRunning("burst") {
		t.Error("a machine that said it is awake has a paused tunnel")
	}
	c2.pauseAsleepTunnel("burst")
	if !c2.TunnelRunning("burst") {
		t.Error("paused the tunnel of a machine that is awake")
	}
}
