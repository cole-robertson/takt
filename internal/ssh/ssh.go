package ssh

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// DefaultKeyPath returns ~/.ssh/takt_ed25519.
func DefaultKeyPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".ssh", "takt_ed25519")
}

// EnsureKey generates an Ed25519 keypair at keyPath if it does not exist.
func EnsureKey(keyPath string) (pubAuthorized string, created bool, err error) {
	if _, err := os.Stat(keyPath); err == nil {
		pub, err := os.ReadFile(keyPath + ".pub")
		return strings.TrimSpace(string(pub)), false, err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return "", false, err
	}
	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", false, err
	}
	pemBlock, err := gossh.MarshalPrivateKey(privKey, "takt")
	if err != nil {
		return "", false, err
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(pemBlock), 0o600); err != nil {
		return "", false, err
	}
	sshPub, err := gossh.NewPublicKey(pubKey)
	if err != nil {
		return "", false, err
	}
	pubLine := strings.TrimSpace(string(gossh.MarshalAuthorizedKey(sshPub))) + " takt\n"
	if err := os.WriteFile(keyPath+".pub", []byte(pubLine), 0o644); err != nil {
		return "", false, err
	}
	return strings.TrimSpace(pubLine), true, nil
}

// Pool caches multiplexed SSH connections keyed by sshHost using Takt's own key.
type Pool struct {
	keyPath string
	mu      sync.Mutex
	clients map[string]*gossh.Client
}

func NewPool(keyPath string) *Pool {
	if keyPath == "" {
		keyPath = DefaultKeyPath()
	}
	return &Pool{
		keyPath: keyPath,
		clients: map[string]*gossh.Client{},
	}
}

func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, c := range p.clients {
		_ = c.Close()
		delete(p.clients, k)
	}
}

func (p *Pool) getClient(ctx context.Context, target string) (*gossh.Client, error) {
	p.mu.Lock()
	if c, ok := p.clients[target]; ok {
		p.mu.Unlock()
		// Quick liveness check via SendRequest.
		if _, _, err := c.SendRequest("keepalive@takt.now", true, nil); err == nil {
			return c, nil
		}
		p.mu.Lock()
		_ = c.Close()
		delete(p.clients, target)
	}
	p.mu.Unlock()

	keyBytes, err := os.ReadFile(p.keyPath)
	if err != nil {
		return nil, fmt.Errorf("read ssh key %s: %w", p.keyPath, err)
	}
	signer, err := gossh.ParsePrivateKey(keyBytes)
	if err != nil {
		return nil, fmt.Errorf("parse ssh key: %w", err)
	}

	user, addr := resolveTarget(target)
	cfg := &gossh.ClientConfig{
		User:            user,
		Auth:            []gossh.AuthMethod{gossh.PublicKeys(signer)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         8 * time.Second,
	}

	dialer := net.Dialer{Timeout: 8 * time.Second, KeepAlive: 15 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("ssh dial %s (%s): %w", target, addr, err)
	}
	c, chans, reqs, err := gossh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh handshake %s: %w", target, err)
	}
	client := gossh.NewClient(c, chans, reqs)

	p.mu.Lock()
	p.clients[target] = client
	p.mu.Unlock()
	return client, nil
}

// Run executes a remote command over SSH, streaming stdout/stderr.
func (p *Pool) Run(ctx context.Context, target, command string, stdin io.Reader, stdout, stderr io.Writer) error {
	client, err := p.getClient(ctx, target)
	if err != nil {
		return err
	}
	sess, err := client.NewSession()
	if err != nil {
		// Drop stale client and retry once.
		p.mu.Lock()
		_ = client.Close()
		delete(p.clients, target)
		p.mu.Unlock()
		client, err = p.getClient(ctx, target)
		if err != nil {
			return err
		}
		sess, err = client.NewSession()
		if err != nil {
			return err
		}
	}
	defer sess.Close()
	sess.Stdin = stdin
	sess.Stdout = stdout
	sess.Stderr = stderr

	done := make(chan error, 1)
	go func() { done <- sess.Run(command) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = sess.Signal(gossh.SIGTERM)
		_ = sess.Close()
		return ctx.Err()
	}
}

// RemoteOSArch detects the remote machine's GOOS and GOARCH.
func (p *Pool) RemoteOSArch(ctx context.Context, target string) (string, string, error) {
	var out bytes.Buffer
	if err := p.Run(ctx, target, "uname -s && uname -m", nil, &out, io.Discard); err != nil {
		return "", "", err
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 2 {
		return "", "", fmt.Errorf("unexpected uname output: %q", out.String())
	}
	goos := strings.ToLower(strings.TrimSpace(lines[0]))
	archRaw := strings.TrimSpace(lines[1])
	var goarch string
	switch archRaw {
	case "x86_64", "amd64":
		goarch = "amd64"
	case "arm64", "aarch64":
		goarch = "arm64"
	default:
		goarch = archRaw
	}
	return goos, goarch, nil
}

// DeployBinary copies localBinPath to ~/.local/bin/takt on target.
func (p *Pool) DeployBinary(ctx context.Context, target, localBinPath string) error {
	f, err := os.Open(localBinPath)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := "sh -c 'mkdir -p \"$HOME/.local/bin\" && cat > \"$HOME/.local/bin/takt.new\" && chmod 755 \"$HOME/.local/bin/takt.new\" && mv \"$HOME/.local/bin/takt.new\" \"$HOME/.local/bin/takt\"'"
	var stderr bytes.Buffer
	if err := p.Run(ctx, target, cmd, f, io.Discard, &stderr); err != nil {
		return fmt.Errorf("deploy binary to %s: %w (%s)", target, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Probe runs `takt worker probe` on target and returns its Machine record.
func (p *Pool) Probe(ctx context.Context, name, target string) (model.Machine, error) {
	var stdout, stderr bytes.Buffer
	cmd := fmt.Sprintf("sh -c '\"$HOME/.local/bin/takt\" worker probe %q %q'", name, target)
	if err := p.Run(ctx, target, cmd, nil, &stdout, &stderr); err != nil {
		return model.Machine{}, fmt.Errorf("probe %s: %w (%s)", target, err, strings.TrimSpace(stderr.String()))
	}
	var m model.Machine
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &m); err != nil {
		return model.Machine{}, fmt.Errorf("decode probe from %s: %w (got %q)", target, err, stdout.String())
	}
	return m, nil
}

// ExecJob runs `takt worker exec` on target and streams stdout to out.
func (p *Pool) ExecJob(ctx context.Context, target string, req worker.ExecRequest, out io.Writer) worker.ExecResult {
	reqBytes, _ := json.Marshal(req)
	var stderr bytes.Buffer
	err := p.Run(ctx, target, "sh -c '\"$HOME/.local/bin/takt\" worker exec'", bytes.NewReader(reqBytes), out, &stderr)
	if res, ok := worker.ParseResultMarker(stderr.String()); ok {
		return res
	}
	if err != nil {
		if exitErr, ok := err.(*gossh.ExitError); ok {
			return worker.ExecResult{ExitCode: exitErr.ExitStatus()}
		}
		return worker.ExecResult{ExitCode: 1, InfraError: "ssh: " + err.Error()}
	}
	return worker.ExecResult{ExitCode: 0}
}

// FreezeJob freezes a running job on a remote Linux host.
func (p *Pool) FreezeJob(ctx context.Context, target, jobID string) error {
	cmd := fmt.Sprintf("sh -c '\"$HOME/.local/bin/takt\" worker freeze %q'", jobID)
	return p.Run(ctx, target, cmd, nil, io.Discard, io.Discard)
}

// StopJob stops a running job on a remote host.
func (p *Pool) StopJob(ctx context.Context, target, jobID string) error {
	cmd := fmt.Sprintf("sh -c '\"$HOME/.local/bin/takt\" worker stop %q'", jobID)
	return p.Run(ctx, target, cmd, nil, io.Discard, io.Discard)
}

// resolveTarget parses optional user@host:port and consults ~/.ssh/config.
func resolveTarget(target string) (user, addr string) {
	user = os.Getenv("USER")
	host := target
	port := "22"

	if at := strings.IndexByte(host, '@'); at >= 0 {
		user = host[:at]
		host = host[at+1:]
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		host, port = h, p
	}

	if cfgHost, cfgUser, cfgPort := lookupSSHConfig(host); cfgHost != "" || cfgUser != "" || cfgPort != "" {
		if cfgHost != "" {
			host = cfgHost
		}
		if cfgUser != "" && !strings.Contains(target, "@") {
			user = cfgUser
		}
		if cfgPort != "" && !strings.Contains(target, ":") {
			port = cfgPort
		}
	}
	if strings.HasSuffix(strings.ToLower(host), ".local") {
		if ip := resolveMDNS(host); ip != "" {
			host = ip
		}
	}
	return user, net.JoinHostPort(host, port)
}

func resolveMDNS(host string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "getent", "ahostsv4", host).Output(); err == nil {
		if fields := strings.Fields(string(out)); len(fields) > 0 && net.ParseIP(fields[0]) != nil {
			return fields[0]
		}
	}
	if out, err := exec.CommandContext(ctx, "avahi-resolve-host-name", "-4", host).Output(); err == nil {
		if fields := strings.Fields(string(out)); len(fields) >= 2 && net.ParseIP(fields[1]) != nil {
			return fields[1]
		}
	}
	return ""
}

func lookupSSHConfig(alias string) (hostName, user, port string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	f, err := os.Open(filepath.Join(home, ".ssh", "config"))
	if err != nil {
		return
	}
	defer f.Close()

	matched := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.ToLower(fields[0])
		if key == "host" {
			matched = false
			for _, pat := range fields[1:] {
				if pat == "*" || pat == alias || strings.EqualFold(pat, alias) {
					matched = true
					break
				}
			}
			continue
		}
		if !matched {
			continue
		}
		switch key {
		case "hostname":
			if hostName == "" {
				hostName = fields[1]
			}
		case "user":
			if user == "" {
				user = fields[1]
			}
		case "port":
			if port == "" {
				port = fields[1]
			}
		}
	}
	return
}

// ListSSHConfigHosts returns concrete host aliases from ~/.ssh/config.
func ListSSHConfigHosts() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	f, err := os.Open(filepath.Join(home, ".ssh", "config"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var hosts []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "host") {
			continue
		}
		for _, h := range fields[1:] {
			if strings.ContainsAny(h, "*?!") || seen[h] {
				continue
			}
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	return hosts
}
