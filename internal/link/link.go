// Package link connects workers to the coordinator without SSH and without
// any inbound port on a worker. A worker dials the coordinator over TLS,
// proves itself with its token, and upgrades the connection; from then on
// the coordinator speaks HTTP/2 to the worker over that same connection, so
// it can call commands the worker runs in its own process and read their
// output as it streams. When the connection drops, the worker dials
// again; jobs it started keep running meanwhile.
package link

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// ConnectPath is where a worker dials in.
	ConnectPath = "/worker/connect"
	upgrade     = "takt-link/1"
)

// PingEvery and PingTimeout bound how long a vanished worker still looks
// connected. A worker on a machine a heavy build saturates can answer
// late, so a ping has three PingEvery's and more to be answered before the
// link drops; a closed connection drops it at once.
var (
	PingEvery   = 5 * time.Second
	PingTimeout = 30 * time.Second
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
	// VMsByDefault: its setup installed what its VMs need (WorkerConfig).
	VMsByDefault bool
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
	// Name is the coordinator's machine name, told to each worker that
	// links up: its CLI names the coordinator when it doesn't answer.
	Name func() string

	mu    sync.Mutex
	conns map[string]*http.ClientConn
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

		VMsByDefault: r.Header.Get("X-Takt-VMs-By-Default") == "1",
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
	coordinator := ""
	if h.Name != nil {
		coordinator = headerSafe(h.Name())
	}
	if coordinator != "" {
		coordinator = "X-Takt-Coordinator: " + coordinator + "\r\n"
	}
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + upgrade + "\r\nX-Takt-Machine: " + name + "\r\n" + coordinator + "\r\n")
	if err := rw.Flush(); err != nil {
		conn.Close()
		return
	}
	cc, err := clientConn(&bufConn{Conn: conn, r: rw.Reader})
	if err != nil {
		conn.Close()
		return
	}
	h.mu.Lock()
	if h.conns == nil {
		h.conns = map[string]*http.ClientConn{}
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

// clientConn speaks HTTP/2 to the worker over the upgraded connection
// (prior knowledge: the TLS under it is the link's own). A quiet link is
// pinged every PingEvery, and fails when a ping goes PingTimeout
// unanswered, so a worker that vanished without closing (power cut,
// sleep) is noticed.
// headerSafe is s with nothing that could end a header line.
func headerSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func clientConn(conn net.Conn) (*http.ClientConn, error) {
	tr := &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil },
		Protocols:   new(http.Protocols),
		HTTP2:       &http.HTTP2Config{SendPingTimeout: PingEvery, PingTimeout: PingTimeout},
	}
	tr.Protocols.SetUnencryptedHTTP2(true)
	return tr.NewClientConn(context.Background(), "http", "worker:0")
}

// watch drops a link once its connection is gone.
func (h *Hub) watch(name string, cc *http.ClientConn) {
	t := time.NewTicker(PingEvery)
	defer t.Stop()
	for range t.C {
		if cc.Err() != nil {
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
	return cc != nil && cc.Err() == nil
}

// bufConn reads first what a bufio.Reader already took off the connection.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// PinnedTransport reaches the coordinator trusting only its pinned key,
// and finds .local names as the link's own dial does.
func PinnedTransport(pin string) *http.Transport {
	return &http.Transport{
		TLSClientConfig: TLSConfigPinned(pin),
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}).DialContext(ctx, Network(addr), ResolveLocal(ctx, addr))
		},
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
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
