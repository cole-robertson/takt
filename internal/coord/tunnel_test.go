package coord

import (
	"context"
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

	// Waking the machine resumes its tunnel; if the wake times out without the
	// worker reconnecting, the tunnel is paused again instead of retrying forever.
	wakeCtx, wakeCancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer wakeCancel()
	if _, err := c2.Wake(wakeCtx, "burst"); err == nil {
		t.Fatal("expected Wake to time out without a reconnecting worker")
	}
	if b, _ := os.ReadFile(sshLog2); !strings.Contains(string(b), "203.0.113.5") {
		t.Errorf("Wake did not resume the tunnel: %s", b)
	}
	time.Sleep(100 * time.Millisecond)
	afterFail1, _ := os.ReadFile(sshLog2)
	time.Sleep(250 * time.Millisecond)
	if afterFail2, _ := os.ReadFile(sshLog2); len(afterFail2) != len(afterFail1) {
		t.Error("ssh kept retrying after a failed wake")
	}

	// If a worker connects concurrently with a failed-wake cleanup,
	// pauseTunnelIfAsleep leaves the connected worker's tunnel running.
	c2.ResumeTunnel("burst")
	joinWith(t, c2, "burst", token)
	waitFor(t, "reconnected worker", 5*time.Second, func() bool {
		cur, _, _ := c2.store.GetMachine("burst")
		return cur.Online && !cur.Asleep()
	})
	c2.pauseTunnelIfAsleep("burst")
	if !c2.TunnelRunning("burst") {
		t.Error("pauseTunnelIfAsleep disconnected a reconnected worker")
	}
}
