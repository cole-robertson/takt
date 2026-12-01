// Package link connects workers to the coordinator without SSH and without
// any inbound port on a worker. A worker dials the coordinator over TLS,
// proves itself with its token, and upgrades the connection; from then on
// the coordinator speaks HTTP/2 to the worker over that same connection, so
// it can ask a worker to run one of its own `takt worker` subcommands and
// read the output as it streams. When the connection drops, the worker dials
// again; jobs it started keep running meanwhile.
package link

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http2"
)

const (
	// ConnectPath is where a worker dials in.
	ConnectPath = "/worker/connect"
	upgrade     = "takt-link/1"
	maxStderr   = 64 << 10
)

// PingEvery and PingTimeout bound how long a vanished worker still looks
// connected.
var (
	PingEvery   = 5 * time.Second
	PingTimeout = 10 * time.Second
	PingMisses  = 3
)

// ErrNotConnected is returned when a machine has no live link.
var ErrNotConnected = errors.New("worker is not connected")

// ErrRevoked tells a worker its token was revoked (takt remove).
var ErrRevoked = errors.New("this machine was removed from Takt")

// PinOf is the SHA-256 of a certificate's public key, written as curl's
// --pinnedpubkey takes it: "sha256//<base64>".
func PinOf(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
}

// Hello is what a worker says about itself when it connects.
type Hello struct {
	Machine string // the name it joined as
	Version string // its takt build
	OS      string
	Arch    string
	// LocalIP is the coordinator's address this worker reached, filled in
	// by the hub: a VM behind the worker can reach the coordinator there.
	LocalIP string
}

// Hub is the coordinator's side: it accepts worker connections and runs
// commands on them.
type Hub struct {
	// Auth checks a worker's token and returns the machine name it may use,
	// ErrRevoked when the token was revoked, or another error to refuse.
	Auth func(token string, hello Hello) (string, error)
	// OnConnect and OnDisconnect are called as links come and go.
	OnConnect    func(name string, hello Hello)
	OnDisconnect func(name string)

	mu    sync.Mutex
	conns map[string]*http2.ClientConn
}

// ServeHTTP accepts a worker's connection at ConnectPath.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), upgrade) {
		http.Error(w, "expected Upgrade: "+upgrade, http.StatusUpgradeRequired)
		return
	}
	hello := Hello{
		Machine: r.Header.Get("X-Takt-Machine"),
		Version: r.Header.Get("X-Takt-Version"),
		OS:      r.Header.Get("X-Takt-OS"),
		Arch:    r.Header.Get("X-Takt-Arch"),
	}
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if host, _, err := net.SplitHostPort(addr.String()); err == nil {
			hello.LocalIP = host
		}
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	name, err := h.Auth(token, hello)
	if errors.Is(err, ErrRevoked) {
		http.Error(w, ErrRevoked.Error(), http.StatusGone)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "connection can't be taken over", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + upgrade + "\r\nX-Takt-Machine: " + name + "\r\n\r\n")
	if err := rw.Flush(); err != nil {
		conn.Close()
		return
	}
	cc, err := (&http2.Transport{}).NewClientConn(&bufConn{Conn: conn, r: rw.Reader})
	if err != nil {
		conn.Close()
		return
	}
	h.mu.Lock()
	if h.conns == nil {
		h.conns = map[string]*http2.ClientConn{}
	}
	if old := h.conns[name]; old != nil {
		_ = old.Close() // a reconnect replaces the link it left behind
	}
	h.conns[name] = cc
	h.mu.Unlock()
	if h.OnConnect != nil {
		h.OnConnect(name, hello)
	}
	go h.watch(name, cc)
}

// watch drops a link once its connection is gone: a ping every few seconds
// notices a worker that vanished without closing (power cut, sleep). A
// worker on a machine a heavy build saturates can answer late, so only
// PingMisses unanswered pings in a row drop it; a closed connection drops
// it at once.
func (h *Hub) watch(name string, cc *http2.ClientConn) {
	t := time.NewTicker(PingEvery)
	defer t.Stop()
	missed := 0
	for range t.C {
		ctx, cancel := context.WithTimeout(context.Background(), PingTimeout)
		err := cc.Ping(ctx)
		cancel()
		if !cc.CanTakeNewRequest() {
			break
		}
		if err == nil {
			missed = 0
			continue
		}
		if missed++; !errors.Is(err, context.DeadlineExceeded) || missed >= PingMisses {
			break
		}
	}
	_ = cc.Close()
	h.mu.Lock()
	current := h.conns[name] == cc
	if current {
		delete(h.conns, name)
	}
	h.mu.Unlock()
	if current && h.OnDisconnect != nil {
		h.OnDisconnect(name)
	}
}

// Drop closes a machine's link (takt remove).
func (h *Hub) Drop(name string) {
	h.mu.Lock()
	cc := h.conns[name]
	h.mu.Unlock()
	if cc != nil {
		_ = cc.Close()
	}
}

// Connected says whether a machine has a live link.
func (h *Hub) Connected(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	cc := h.conns[name]
	return cc != nil && cc.CanTakeNewRequest()
}

// Exec runs `takt worker <args...>` on a connected machine, feeding stdin
// and streaming its stdout; its stderr is returned whole once it exits.
// The exit code is the command's; err means it could not be run or finish.
func (h *Hub) Exec(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	h.mu.Lock()
	cc := h.conns[name]
	h.mu.Unlock()
	if cc == nil {
		return -1, ErrNotConnected
	}
	if stdin == nil {
		stdin = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://worker/exec", stdin)
	if err != nil {
		return -1, err
	}
	argsJSON, _ := json.Marshal(args)
	req.Header.Set("X-Takt-Args", string(argsJSON))
	resp, err := cc.RoundTrip(req)
	if err != nil {
		return -1, fmt.Errorf("%s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		// Only the subcommand: its arguments can carry a join token.
		return -1, fmt.Errorf("%s refused %q: %s", name, args[0], strings.TrimSpace(string(msg)))
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if _, err := io.Copy(stdout, resp.Body); err != nil {
		return -1, fmt.Errorf("%s: output cut off: %w", name, err)
	}
	if stderr != nil {
		if b, err := base64.StdEncoding.DecodeString(resp.Trailer.Get("X-Takt-Stderr")); err == nil {
			_, _ = stderr.Write(b)
		}
	}
	code, err := strconv.Atoi(resp.Trailer.Get("X-Takt-Exit"))
	if err != nil {
		return -1, fmt.Errorf("%s: no exit status", name)
	}
	return code, nil
}

// bufConn reads first what a bufio.Reader already took off the connection.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// limitedBuffer keeps the last max bytes written to it.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.buf.Write(p)
	if over := b.buf.Len() - b.max; over > 0 {
		b.buf.Next(over)
	}
	return len(p), nil
}

// TLSConfigPinned verifies the coordinator by its public key pin alone: the
// certificate is self-signed, so the pin from the join line is the trust.
func TLSConfigPinned(pin string) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // checked by VerifyPeerCertificate against the pin
		NextProtos:         []string{"http/1.1"},
		MinVersion:         tls.VersionTLS12,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("coordinator sent no certificate")
			}
			cert, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			if got := PinOf(cert); got != pin {
				return fmt.Errorf("coordinator's key %s doesn't match the pinned %s", got, pin)
			}
			return nil
		},
	}
}
