package coord

import (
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
