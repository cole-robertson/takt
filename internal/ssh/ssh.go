package ssh

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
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
	if keyPath == "" {
		keyPath = DefaultKeyPath()
	}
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

// InstallKey appends Takt's public key to target's ~/.ssh/authorized_keys using the user's
// system ssh (which leverages their existing ssh-agent and ~/.ssh/config). Idempotent.
func InstallKey(ctx context.Context, keyPath, target string) error {
	if keyPath == "" {
		keyPath = DefaultKeyPath()
	}
	pub, _, err := EnsureKey(keyPath)
	if err != nil {
		return fmt.Errorf("ensure takt ssh key: %w", err)
	}
	remoteCmd := "sh -c 'umask 077; mkdir -p ~/.ssh; touch ~/.ssh/authorized_keys; key=$(cat); grep -qxF \"$key\" ~/.ssh/authorized_keys || printf \"%s\\n\" \"$key\" >> ~/.ssh/authorized_keys'"
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=8", target, remoteCmd)
	cmd.Stdin = strings.NewReader(pub + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("install takt key on %s via system ssh: %w (%s)\nRun manually: ssh-copy-id -i %s.pub %s", target, err, msg, keyPath, target)
		}
		return fmt.Errorf("install takt key on %s via system ssh: %w\nRun manually: ssh-copy-id -i %s.pub %s", target, err, keyPath, target)
	}
	return nil
}

// IsAuthError reports whether err looks like an SSH authentication rejection.
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "unable to authenticate") ||
		strings.Contains(s, "no supported methods remain") ||
		strings.Contains(s, "permission denied")
}

// Pool caches multiplexed SSH connections keyed by sshHost using Takt's own key.
type Pool struct {
	keyPath  string
	mu       sync.Mutex
	clients  map[string]*gossh.Client
	targetOS map[string]string
}

func NewPool(keyPath string) *Pool {
	if keyPath == "" {
		keyPath = DefaultKeyPath()
	}
	return &Pool{
		keyPath:  keyPath,
		clients:  map[string]*gossh.Client{},
		targetOS: map[string]string{},
	}
}

// SetTargetOS records the detected GOOS for a target host so Windows OpenSSH
// targets use cmd.exe / PowerShell invocations instead of POSIX sh.
func (p *Pool) SetTargetOS(target, goos string) {
	if target == "" || goos == "" {
		return
	}
	p.mu.Lock()
	p.targetOS[target] = strings.ToLower(goos)
	p.mu.Unlock()
}

func (p *Pool) isWindows(target string) bool {
	p.mu.Lock()
	goos := p.targetOS[target]
	p.mu.Unlock()
	return goos == "windows"
}

func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, c := range p.clients {
		_ = c.Close()
		delete(p.clients, k)
	}
}

// Drop closes and removes any cached SSH connection for target (e.g. when heartbeat detects it offline).
func (p *Pool) Drop(target string) {
	p.mu.Lock()
	if c, ok := p.clients[target]; ok {
		_ = c.Close()
		delete(p.clients, target)
	}
	p.mu.Unlock()
}

// sendKeepalive sends an SSH keepalive request bounded by ctx. If ctx expires
// (e.g. a suspended laptop with a half-open TCP socket), the client is closed
// immediately so the blocked SendRequest unblocks right away.
func sendKeepalive(ctx context.Context, c *gossh.Client) error {
	ch := make(chan error, 1)
	go func() {
		_, _, err := c.SendRequest("keepalive@takt.now", true, nil)
		ch <- err
	}()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		_ = c.Close()
		return ctx.Err()
	}
}

func (p *Pool) getClient(ctx context.Context, target string) (*gossh.Client, error) {
	p.mu.Lock()
	if c, ok := p.clients[target]; ok {
		p.mu.Unlock()
		kaCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		err := sendKeepalive(kaCtx, c)
		cancel()
		if err == nil {
			return c, nil
		}
		p.mu.Lock()
		_ = c.Close()
		if p.clients[target] == c {
			delete(p.clients, target)
		}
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
		Timeout:         4 * time.Second,
	}

	dialer := net.Dialer{Timeout: 4 * time.Second, KeepAlive: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("ssh dial %s (%s): %w", target, addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	}
	c, chans, reqs, err := gossh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh handshake %s: %w", target, err)
	}
	_ = conn.SetDeadline(time.Time{})
	client := gossh.NewClient(c, chans, reqs)

	p.mu.Lock()
	p.clients[target] = client
	p.mu.Unlock()
	return client, nil
}

// UnreachableError means no SSH session could be opened to the host: the
// dial, handshake, keepalive, or session open failed. Only this kind of
// failure says a machine is offline.
type UnreachableError struct{ Err error }

func (e *UnreachableError) Error() string { return e.Err.Error() }
func (e *UnreachableError) Unwrap() error { return e.Err }

// SlowError means the session was open and the host still answered SSH
// keepalives, but the remote command did not finish before ctx expired.
type SlowError struct{ Err error }

func (e *SlowError) Error() string { return "remote command still running: " + e.Err.Error() }
func (e *SlowError) Unwrap() error { return e.Err }

// IsUnreachable reports whether err means the SSH host could not be reached.
func IsUnreachable(err error) bool {
	var u *UnreachableError
	return errors.As(err, &u)
}

// IsSlow reports whether err is a remote command that outlived its deadline on a reachable host.
func IsSlow(err error) bool {
	var s *SlowError
	return errors.As(err, &s)
}

// Run executes a remote command over SSH, streaming stdout/stderr.
func (p *Pool) Run(ctx context.Context, target, command string, stdin io.Reader, stdout, stderr io.Writer) error {
	client, err := p.getClient(ctx, target)
	if err != nil {
		return &UnreachableError{Err: err}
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
			return &UnreachableError{Err: err}
		}
		sess, err = client.NewSession()
		if err != nil {
			return &UnreachableError{Err: err}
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
		if ctx.Err() != context.DeadlineExceeded {
			return ctx.Err() // cancelled by the caller, not a verdict on the host
		}
		// Tell a busy host apart from a dead link: a half-open connection
		// (suspended laptop, pulled cable) stops answering keepalives too.
		kaCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		kaErr := sendKeepalive(kaCtx, client)
		cancel()
		if kaErr != nil {
			p.mu.Lock()
			if p.clients[target] == client {
				delete(p.clients, target)
			}
			p.mu.Unlock()
			return &UnreachableError{Err: fmt.Errorf("ssh %s: no keepalive answer after %v: %w", target, ctx.Err(), kaErr)}
		}
		return &SlowError{Err: ctx.Err()}
	}
}

// RemoteOSArch detects the remote machine's GOOS and GOARCH.
func (p *Pool) RemoteOSArch(ctx context.Context, target string) (string, string, error) {
	var out bytes.Buffer
	if err := p.Run(ctx, target, "uname -s && uname -m", nil, &out, io.Discard); err == nil {
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) >= 2 {
			goos := strings.ToLower(strings.TrimSpace(lines[0]))
			goarch := normalizeArch(strings.TrimSpace(lines[1]))
			p.SetTargetOS(target, goos)
			return goos, goarch, nil
		}
	}
	// Windows OpenSSH fallback (cmd.exe default shell).
	out.Reset()
	if err := p.Run(ctx, target, "cmd /c echo %OS%& echo %PROCESSOR_ARCHITECTURE%", nil, &out, io.Discard); err != nil {
		return "", "", fmt.Errorf("detect remote os/arch on %s: %w", target, err)
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(out.String(), "\r\n", "\n")), "\n")
	if len(lines) < 2 {
		return "", "", fmt.Errorf("unexpected windows os output: %q", out.String())
	}
	if strings.Contains(strings.ToLower(lines[0]), "windows") {
		goarch := normalizeArch(strings.TrimSpace(lines[1]))
		p.SetTargetOS(target, "windows")
		return "windows", goarch, nil
	}
	return "", "", fmt.Errorf("unrecognized remote os output: %q", out.String())
}

func normalizeArch(raw string) string {
	switch strings.ToLower(raw) {
	case "x86_64", "amd64":
		return "amd64"
	case "arm64", "aarch64":
		return "arm64"
	default:
		return strings.ToLower(raw)
	}
}

// DeployBinary copies localBinPath to ~/.local/bin/takt (or %USERPROFILE%\.local\bin\takt.exe on Windows).
func (p *Pool) DeployBinary(ctx context.Context, target, localBinPath string) error {
	f, err := os.Open(localBinPath)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := "sh -c 'mkdir -p \"$HOME/.local/bin\" && cat > \"$HOME/.local/bin/takt.new\" && chmod 755 \"$HOME/.local/bin/takt.new\" && mv \"$HOME/.local/bin/takt.new\" \"$HOME/.local/bin/takt\"'"
	if p.isWindows(target) {
		cmd = `powershell -NoProfile -Command "$dir = Join-Path $env:USERPROFILE '.local\bin'; New-Item -ItemType Directory -Force -Path $dir | Out-Null; $dst = Join-Path $dir 'takt.exe'; $tmp = $dst + '.new'; $in = [Console]::OpenStandardInput(); $out = [System.IO.File]::Create($tmp); $in.CopyTo($out); $out.Close(); Move-Item -Force $tmp $dst"`
	}
	var stderr bytes.Buffer
	if err := p.Run(ctx, target, cmd, f, io.Discard, &stderr); err != nil {
		return fmt.Errorf("deploy binary to %s: %w (%s)", target, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// CheckTools asks a remote worker which of the requested CLI tools exist on its PATH.
func (p *Pool) CheckTools(ctx context.Context, target string, tools []string) ([]string, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	var quoted []string
	for _, t := range tools {
		quoted = append(quoted, fmt.Sprintf("%q", t))
	}
	var stdout, stderr bytes.Buffer
	cmd := fmt.Sprintf("sh -c '\"$HOME/.local/bin/takt\" worker check-tools %s'", strings.Join(quoted, " "))
	if p.isWindows(target) {
		cmd = fmt.Sprintf(`cmd /c "%%USERPROFILE%%\.local\bin\takt.exe" worker check-tools %s`, strings.Join(tools, " "))
	}
	if err := p.Run(ctx, target, cmd, nil, &stdout, &stderr); err != nil {
		return nil, err
	}
	var found []string
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &found); err != nil {
		return nil, err
	}
	return found, nil
}

// Probe runs `takt worker probe` on target and returns its Machine record.
func (p *Pool) Probe(ctx context.Context, name, target string) (model.Machine, error) {
	var stdout, stderr bytes.Buffer
	cmd := fmt.Sprintf("sh -c '\"$HOME/.local/bin/takt\" worker probe %q %q'", name, target)
	if p.isWindows(target) {
		cmd = fmt.Sprintf(`cmd /c "%%USERPROFILE%%\.local\bin\takt.exe" worker probe %s %s`, name, target)
	}
	if err := p.Run(ctx, target, cmd, nil, &stdout, &stderr); err != nil {
		return model.Machine{}, fmt.Errorf("probe %s: %w (%s)", target, err, strings.TrimSpace(stderr.String()))
	}
	var m model.Machine
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &m); err != nil {
		return model.Machine{}, fmt.Errorf("decode probe from %s: %w (got %q)", target, err, stdout.String())
	}
	return m, nil
}

// StartDetachedJob starts a detached job on target that survives SSH disconnect and coordinator restarts.
func (p *Pool) StartDetachedJob(ctx context.Context, target string, req worker.ExecRequest) error {
	reqBytes, _ := json.Marshal(req)
	var stderr bytes.Buffer
	var err error
	if p.isWindows(target) {
		b64 := base64.StdEncoding.EncodeToString(reqBytes)
		cmd := fmt.Sprintf(`& "$env:USERPROFILE\.local\bin\takt.exe" worker start --b64 %s`, b64)
		err = p.Run(ctx, target, cmd, nil, io.Discard, &stderr)
	} else {
		cmd := "sh -c '\"$HOME/.local/bin/takt\" worker start'"
		err = p.Run(ctx, target, cmd, bytes.NewReader(reqBytes), io.Discard, &stderr)
	}
	if err != nil {
		return fmt.Errorf("start detached on %s: %w (%s)", target, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// AttachJob attaches to a detached job on target starting at byte offset and streams stdout to out.
func (p *Pool) AttachJob(ctx context.Context, target, jobID string, attempt int, offset int64, out io.Writer) worker.ExecResult {
	var stderr bytes.Buffer
	var err error
	if p.isWindows(target) {
		cmd := fmt.Sprintf(`& "$env:USERPROFILE\.local\bin\takt.exe" worker attach %s %d %d`, jobID, attempt, offset)
		err = p.Run(ctx, target, cmd, nil, out, &stderr)
	} else {
		cmd := fmt.Sprintf("sh -c '\"$HOME/.local/bin/takt\" worker attach %q %d %d'", jobID, attempt, offset)
		err = p.Run(ctx, target, cmd, nil, out, &stderr)
	}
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

// ExecJob runs `takt worker exec` on target and streams stdout to out.
func (p *Pool) ExecJob(ctx context.Context, target string, req worker.ExecRequest, out io.Writer) worker.ExecResult {
	reqBytes, _ := json.Marshal(req)
	var stderr bytes.Buffer
	var err error
	if p.isWindows(target) {
		b64 := base64.StdEncoding.EncodeToString(reqBytes)
		cmd := fmt.Sprintf(`& "$env:USERPROFILE\.local\bin\takt.exe" worker exec --b64 %s`, b64)
		err = p.Run(ctx, target, cmd, nil, out, &stderr)
	} else {
		cmd := "sh -c '\"$HOME/.local/bin/takt\" worker exec'"
		err = p.Run(ctx, target, cmd, bytes.NewReader(reqBytes), out, &stderr)
	}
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
	if p.isWindows(target) {
		return nil
	}
	cmd := fmt.Sprintf("sh -c '\"$HOME/.local/bin/takt\" worker freeze %q'", jobID)
	return p.Run(ctx, target, cmd, nil, io.Discard, io.Discard)
}

// StopJob stops a running job on a remote host.
func (p *Pool) StopJob(ctx context.Context, target, jobID string) error {
	cmd := fmt.Sprintf("sh -c '\"$HOME/.local/bin/takt\" worker stop %q'", jobID)
	if p.isWindows(target) {
		cmd = fmt.Sprintf(`cmd /c "%%USERPROFILE%%\.local\bin\takt.exe" worker stop %s`, jobID)
	}
	return p.Run(ctx, target, cmd, nil, io.Discard, io.Discard)
}

// ReapJobs runs `takt worker reap` on target, keeping the listed
// "<job>-r<attempt>" keys, and returns what it stopped.
func (p *Pool) ReapJobs(ctx context.Context, target string, keep []string, grace time.Duration) (worker.ReapResult, error) {
	if p.isWindows(target) {
		return worker.ReapResult{}, nil
	}
	body, _ := json.Marshal(map[string]any{"keep": keep, "grace_sec": int(grace.Seconds())})
	var stdout, stderr bytes.Buffer
	cmd := "sh -c '\"$HOME/.local/bin/takt\" worker reap'"
	if err := p.Run(ctx, target, cmd, bytes.NewReader(body), &stdout, &stderr); err != nil {
		return worker.ReapResult{}, fmt.Errorf("reap on %s: %w (%s)", target, err, strings.TrimSpace(stderr.String()))
	}
	var res worker.ReapResult
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &res); err != nil {
		return worker.ReapResult{}, fmt.Errorf("decode reap from %s: %w", target, err)
	}
	return res, nil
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
