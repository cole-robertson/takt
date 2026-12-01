package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Reverse SSH tunnels: a machine that can't reach the coordinator (a VPS
// with no tailnet, no port open at home) joins through a tunnel the
// coordinator keeps open from its own machine. ssh -N -R makes the host's
// 127.0.0.1:<port> reach the coordinator's worker port; the worker dials
// that. The coordinator logs in with a key of its own, which takt join
// installs on the host restricted to that one forward. Workers still pin
// the coordinator's key, so the tunnel carries the same TLS as any link.

// Tunnel is one machine's reverse tunnel.
type Tunnel struct {
	Machine string `json:"machine"`
	Host    string `json:"host"`           // what ssh connects to (resolved by takt join: no alias needed here)
	User    string `json:"user,omitempty"` // the login there
	Port    int    `json:"port,omitempty"` // its ssh port
	Remote  int    `json:"remote"`         // the port it listens on, on the host's 127.0.0.1
}

// TunnelKeyComment marks the key line takt join adds to the host's
// authorized_keys; the worker removes that line when it uninstalls.
const TunnelKeyComment = "takt-tunnel"

// tunnelBackoff is how long a tunnel waits before reconnecting, doubled
// after each quick failure up to tunnelBackoffMax.
var (
	tunnelBackoff    = 2 * time.Second
	tunnelBackoffMax = time.Minute
	tunnelLinger     = 3 * time.Minute // after takt remove: long enough for the worker to hear and uninstall
)

type tunnels struct {
	mu      sync.Mutex
	running map[string]context.CancelFunc
	up      map[string]bool
}

func (c *Coordinator) tunnelsPath() string { return filepath.Join(c.stateDir, "tunnels.json") }
func (c *Coordinator) tunnelKeyPath() string {
	return filepath.Join(c.stateDir, "tunnel_ed25519")
}

func sshBin() string {
	if s := os.Getenv("TAKT_SSH"); s != "" {
		return s
	}
	return "ssh"
}

// TunnelKey is the public key the coordinator's tunnels log in with,
// made on first use.
func (c *Coordinator) TunnelKey() (string, error) {
	key := c.tunnelKeyPath()
	if _, err := os.Stat(key); err != nil {
		gen := os.Getenv("TAKT_SSH_KEYGEN")
		if gen == "" {
			gen = "ssh-keygen"
		}
		out, err := exec.Command(gen, "-q", "-t", "ed25519", "-N", "", "-C", TunnelKeyComment, "-f", key).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("making the tunnel key with ssh-keygen: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(pub)), nil
}

func (c *Coordinator) loadTunnels() []Tunnel {
	var ts []Tunnel
	if b, err := os.ReadFile(c.tunnelsPath()); err == nil {
		_ = json.Unmarshal(b, &ts)
	}
	return ts
}

func (c *Coordinator) saveTunnels(ts []Tunnel) error {
	b, _ := json.MarshalIndent(ts, "", "  ")
	return os.WriteFile(c.tunnelsPath(), b, 0o600)
}

// TunnelFor is the tunnel a machine is reached through, if any.
func (c *Coordinator) TunnelFor(machine string) (Tunnel, bool) {
	for _, t := range c.loadTunnels() {
		if t.Machine == machine {
			return t, true
		}
	}
	return Tunnel{}, false
}

// AddTunnel records a machine's tunnel and starts keeping it open.
func (c *Coordinator) AddTunnel(t Tunnel) error {
	if t.Machine == "" || t.Host == "" || t.Remote <= 0 || t.Remote > 65535 {
		return errors.New("a tunnel needs a machine, a host and a port")
	}
	if strings.HasPrefix(t.Host, "-") || strings.HasPrefix(t.User, "-") {
		return errors.New("that host isn't one ssh can take")
	}
	if _, err := c.TunnelKey(); err != nil {
		return err
	}
	c.tunnels.mu.Lock()
	ts := c.loadTunnels()
	kept := ts[:0]
	for _, o := range ts {
		if o.Machine != t.Machine {
			kept = append(kept, o)
		}
	}
	err := c.saveTunnels(append(kept, t))
	c.tunnels.mu.Unlock()
	if err != nil {
		return err
	}
	c.startTunnel(t)
	return nil
}

// RemoveTunnel stops a machine's tunnel after delay and forgets it.
func (c *Coordinator) RemoveTunnel(machine string, delay time.Duration) bool {
	if _, ok := c.TunnelFor(machine); !ok {
		return false
	}
	stop := func() {
		c.tunnels.mu.Lock()
		defer c.tunnels.mu.Unlock()
		if cancel, ok := c.tunnels.running[machine]; ok {
			cancel()
			delete(c.tunnels.running, machine)
		}
		ts := c.loadTunnels()
		kept := ts[:0]
		for _, o := range ts {
			if o.Machine != machine {
				kept = append(kept, o)
			}
		}
		_ = c.saveTunnels(kept)
	}
	if delay <= 0 {
		stop()
	} else {
		time.AfterFunc(delay, stop)
	}
	return true
}

// StartTunnels keeps every recorded tunnel open, for as long as ctx.
func (c *Coordinator) StartTunnels(ctx context.Context) {
	for _, t := range c.loadTunnels() {
		c.startTunnel(t)
	}
	go func() {
		<-ctx.Done()
		c.tunnels.mu.Lock()
		defer c.tunnels.mu.Unlock()
		for m, cancel := range c.tunnels.running {
			cancel()
			delete(c.tunnels.running, m)
		}
	}()
}

// tunnelArgs is the ssh command line that keeps t open to the
// coordinator's worker port.
func (c *Coordinator) tunnelArgs(t Tunnel) []string {
	c.mu.Lock()
	port := c.linkPort
	c.mu.Unlock()
	known := filepath.Join(c.stateDir, "tunnel_known_hosts")
	args := []string{"-N",
		"-o", "BatchMode=yes",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=" + known,
		"-o", "IdentitiesOnly=yes",
		"-i", c.tunnelKeyPath(),
		"-R", net.JoinHostPort("127.0.0.1", strconv.Itoa(t.Remote)) + ":" + net.JoinHostPort("127.0.0.1", port),
	}
	if t.Port > 0 {
		args = append(args, "-p", strconv.Itoa(t.Port))
	}
	if t.User != "" {
		args = append(args, "-l", t.User)
	}
	return append(args, "--", t.Host)
}

// TunnelUp says whether a machine's tunnel is connected now.
func (c *Coordinator) TunnelUp(machine string) bool {
	c.tunnels.mu.Lock()
	defer c.tunnels.mu.Unlock()
	return c.tunnels.up[machine]
}

func (c *Coordinator) startTunnel(t Tunnel) {
	c.tunnels.mu.Lock()
	if c.tunnels.running == nil {
		c.tunnels.running = map[string]context.CancelFunc{}
		c.tunnels.up = map[string]bool{}
	}
	if cancel, ok := c.tunnels.running[t.Machine]; ok {
		cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.tunnels.running[t.Machine] = cancel
	c.tunnels.mu.Unlock()
	go c.keepTunnel(ctx, t)
}

// keepTunnel runs ssh for t until ctx ends, reconnecting with backoff.
func (c *Coordinator) keepTunnel(ctx context.Context, t Tunnel) {
	backoff := tunnelBackoff
	for ctx.Err() == nil {
		for c.linkPortNow() == "" && ctx.Err() == nil {
			time.Sleep(200 * time.Millisecond)
		}
		started := time.Now()
		cmd := exec.CommandContext(ctx, sshBin(), c.tunnelArgs(t)...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Start()
		if err == nil {
			c.setTunnelUp(t.Machine, true)
			err = cmd.Wait()
			c.setTunnelUp(t.Machine, false)
		}
		if ctx.Err() != nil {
			return
		}
		msg := strings.TrimSpace(stderr.String())
		if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
			msg = msg[i+1:]
		}
		if time.Since(started) > 2*time.Minute {
			backoff = tunnelBackoff // it held: start over
		}
		fmt.Fprintf(os.Stderr, "takt: the SSH tunnel to %s (%s) closed (%v %s); reconnecting in %s\n", t.Machine, t.Host, err, msg, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff *= 2; backoff > tunnelBackoffMax {
			backoff = tunnelBackoffMax
		}
	}
}

func (c *Coordinator) setTunnelUp(machine string, up bool) {
	c.tunnels.mu.Lock()
	defer c.tunnels.mu.Unlock()
	if c.tunnels.up != nil {
		c.tunnels.up[machine] = up
	}
}

func (c *Coordinator) linkPortNow() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.linkPort
}
