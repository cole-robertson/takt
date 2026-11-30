package link

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"golang.org/x/net/http2"
)

// WorkerConfig is what a worker needs to reach its coordinator; the join
// line writes it once.
type WorkerConfig struct {
	URL string `json:"url"` // https://workstation.local:7743: the address that last worked
	// URLs are every address the coordinator can be reached at (its .local
	// name, its Tailscale name and address): a worker off the LAN still
	// finds it. Configs from before list only URL.
	URLs  []string `json:"urls,omitempty"`
	Token string   `json:"token"` // minted by takt join-command
	Pin   string   `json:"pin"`   // sha256//… of the coordinator's key
	Name  string   `json:"name"`  // the machine's name in Takt

	// OnLink is told the address a link came up on, to remember it.
	OnLink func(url string) `json:"-"`
}

// RestartAfter is how long a worker keeps failing to reach the coordinator
// before it exits for its service manager to start it afresh. After the Mac
// moved from a USB adapter to its built-in Ethernet, its running worker timed
// out on every dial while a new process connected at once.
var RestartAfter = 3 * time.Minute

// ErrStuck means the worker gave up dialing so that a fresh process can.
var ErrStuck = errors.New("couldn't reach the coordinator for a while; restarting")

// Addresses lists where to reach the coordinator, best first.
func (c WorkerConfig) Addresses() []string {
	if len(c.URLs) > 0 {
		return c.URLs
	}
	return []string{c.URL}
}

// Serve keeps the worker connected: it dials, serves the coordinator's
// requests until the link drops, and dials again with backoff. It returns
// when ctx ends, or ErrRevoked when the coordinator removed this machine.
func Serve(ctx context.Context, cfg WorkerConfig, hello Hello, handler http.Handler, logf func(string, ...any)) error {
	backoff := time.Second
	var failingSince time.Time
	addrs := cfg.Addresses()
	cur := 0
	for i, a := range addrs {
		if a == cfg.URL {
			cur = i // start with the address that last worked
		}
	}
	tried := 0
	for {
		started := time.Now()
		try := cfg
		try.URL = addrs[cur]
		up := false
		err := serveOnce(ctx, try, hello, handler, func() {
			up = true
			if cfg.OnLink != nil {
				cfg.OnLink(try.URL)
			}
		})
		if errors.Is(err, ErrRevoked) || ctx.Err() != nil {
			return err
		}
		if up {
			// It was linked, then dropped: dial the same address again soon.
			backoff, failingSince, tried = time.Second, time.Time{}, 0
		} else {
			if failingSince.IsZero() {
				failingSince = started
			}
			if time.Since(failingSince) > RestartAfter {
				return fmt.Errorf("%w: %v", ErrStuck, err)
			}
			cur = (cur + 1) % len(addrs)
			if tried++; tried < len(addrs) {
				logf("takt worker: %s didn't answer (%v); trying %s", try.URL, err, addrs[cur])
				continue // the next address at once; back off once all failed
			}
			tried = 0
		}
		logf("takt worker: link to %s lost (%v); dialing again in %s", try.URL, err, backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func serveOnce(ctx context.Context, cfg WorkerConfig, hello Hello, handler http.Handler, onUp func()) error {
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}, Config: TLSConfigPinned(cfg.Pin)}
	raw, err := d.DialContext(ctx, Network(host), ResolveLocal(ctx, host))
	if err != nil {
		return err
	}
	conn := raw.(*tls.Conn)
	req, _ := http.NewRequest(http.MethodGet, strings.TrimRight(cfg.URL, "/")+ConnectPath, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", upgrade)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("X-Takt-Machine", hello.Machine)
	req.Header.Set("X-Takt-Version", hello.Version)
	req.Header.Set("X-Takt-OS", hello.OS)
	req.Header.Set("X-Takt-Arch", hello.Arch)
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := req.Write(conn); err != nil {
		conn.Close()
		return err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return err
	}
	if resp.StatusCode == http.StatusGone {
		conn.Close()
		return ErrRevoked
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		buf := make([]byte, 512)
		n, _ := resp.Body.Read(buf)
		conn.Close()
		return fmt.Errorf("coordinator refused the link: %s %s", resp.Status, strings.TrimSpace(string(buf[:n])))
	}
	_ = conn.SetDeadline(time.Time{})
	if onUp != nil {
		onUp()
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()
	srv := &http2.Server{IdleTimeout: 0, ReadIdleTimeout: 30 * time.Second, PingTimeout: 15 * time.Second}
	srv.ServeConn(&bufConn{Conn: conn, r: br}, &http2.ServeConnOpts{Context: ctx, Handler: handler})
	close(done)
	return errors.New("connection closed")
}

// Network is "tcp4" for a .local name: mDNS often answers with an IPv6
// link-local address first, which firewalls opened for the LAN don't cover.
func Network(hostport string) string {
	host, _, _ := net.SplitHostPort(hostport)
	if strings.HasSuffix(strings.ToLower(host), ".local") {
		return "tcp4"
	}
	return "tcp"
}

// ResolveLocal turns a .local name into an IPv4 address through the
// system's resolver (nss-mdns), which Go's own resolver can't use in a
// static binary on Linux. Other names, and failures, pass through.
func ResolveLocal(ctx context.Context, hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || !strings.HasSuffix(strings.ToLower(host), ".local") || runtime.GOOS != "linux" {
		return hostport
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "getent", "ahostsv4", host).Output()
	if err != nil {
		return hostport
	}
	if f := strings.Fields(string(out)); len(f) > 0 && net.ParseIP(f[0]) != nil {
		return net.JoinHostPort(f[0], port)
	}
	return hostport
}

// ExecHandler serves the coordinator's /exec: it runs `bin worker <args>`
// for allowed subcommands only, streaming stdout and sending stderr and the
// exit code as trailers.
func ExecHandler(bin string, allowed map[string]bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/exec" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var args []string
		if err := json.Unmarshal([]byte(r.Header.Get("X-Takt-Args")), &args); err != nil || len(args) == 0 {
			http.Error(w, "bad arguments", http.StatusBadRequest)
			return
		}
		if !allowed[args[0]] {
			http.Error(w, "this worker doesn't run "+args[0], http.StatusForbidden)
			return
		}
		cmd := exec.CommandContext(r.Context(), bin, append([]string{"worker"}, args...)...)
		cmd.Stdin = r.Body
		w.Header().Set("Trailer", "X-Takt-Exit, X-Takt-Stderr")
		w.WriteHeader(http.StatusOK)
		fw := &flushWriter{w: w}
		if f, ok := w.(http.Flusher); ok {
			fw.f = f
		}
		cmd.Stdout = fw
		stderr := &limitedBuffer{max: maxStderr}
		cmd.Stderr = stderr
		code := 0
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				code = 127
				fmt.Fprintf(stderr, "takt worker: %v\n", err)
			}
		}
		w.Header().Set("X-Takt-Exit", fmt.Sprint(code))
		w.Header().Set("X-Takt-Stderr", base64.StdEncoding.EncodeToString(stderr.buf.Bytes()))
	})
}

type flushWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func (fw *flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if fw.f != nil {
		fw.f.Flush()
	}
	return n, err
}
