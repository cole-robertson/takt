package link

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// A worker dials in, the hub runs a command on it, and a revoked token
// tells the worker to stop.
func TestWorkerDialsInAndRunsCommands(t *testing.T) {
	cert, pin, err := LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	revoked := false
	connected := make(chan string, 4)
	hub := &Hub{
		Auth: func(token string, h Hello) (string, error) {
			if revoked {
				return "", ErrRevoked
			}
			if token != "good" {
				return "", errors.New("unknown token")
			}
			return h.Machine, nil
		},
		OnConnect: func(name string, _ Hello) { connected <- name },
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(ConnectPath, hub)
	go (&http.Server{Handler: mux}).Serve(ln)
	defer ln.Close()

	// The worker runs this test binary's own helper as `worker`.
	bin, _ := os.Executable()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ExecHandler(bin, map[string]bool{"echo": true}).ServeHTTP(w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := WorkerConfig{URL: "https://" + ln.Addr().String(), Token: "good", Pin: pin, Name: "gpubox"}
	errc := make(chan error, 1)
	go func() { errc <- Serve(ctx, cfg, Hello{Machine: "gpubox"}, handler, t.Logf) }()

	select {
	case name := <-connected:
		if name != "gpubox" {
			t.Fatalf("connected as %q", name)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker never connected")
	}

	var out, errOut bytes.Buffer
	code, err := hub.Exec(context.Background(), "gpubox", []string{"echo", "hello"}, strings.NewReader("from stdin"), &out, &errOut)
	if err != nil || code != 3 || out.String() != "hello from stdin" || errOut.String() != "to stderr" {
		t.Fatalf("code=%d err=%v out=%q stderr=%q", code, err, out.String(), errOut.String())
	}
	if _, err := hub.Exec(context.Background(), "gpubox", []string{"rm", "-rf"}, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "doesn't run rm") {
		t.Fatalf("ran a command it shouldn't: %v", err)
	}
	if _, err := hub.Exec(context.Background(), "laptop", []string{"echo"}, nil, nil, nil); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("exec on an unconnected machine: %v", err)
	}

	// A wrong pin is refused before any token is sent.
	bad := cfg
	bad.Pin = "sha256//AAAA"
	if err := serveOnce(ctx, bad, Hello{Machine: "gpubox"}, handler, nil); err == nil || !strings.Contains(err.Error(), "doesn't match the pinned") {
		t.Fatalf("wrong pin: %v", err)
	}

	revoked = true
	hub.Drop("gpubox")
	select {
	case err := <-errc:
		if !errors.Is(err, ErrRevoked) {
			t.Fatalf("worker stopped with %v, want ErrRevoked", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("worker kept going after its token was revoked")
	}
	_ = net.ErrClosed
}

// TestMain lets this test binary act as `takt worker echo` for the handler.
func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == "worker" && os.Args[2] == "echo" {
		in := new(bytes.Buffer)
		_, _ = in.ReadFrom(os.Stdin)
		os.Stdout.WriteString(strings.Join(os.Args[3:], " ") + " " + in.String())
		os.Stderr.WriteString("to stderr")
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func TestAWorkerThatCantConnectGivesUpForAFreshStart(t *testing.T) {
	old := RestartAfter
	RestartAfter = 2 * time.Second
	defer func() { RestartAfter = old }()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close() // nothing listens: every dial fails
	cfg := WorkerConfig{URL: "https://" + addr, Token: "t", Pin: "sha256//x", Name: "w"}
	start := time.Now()
	err := Serve(context.Background(), cfg, Hello{Machine: "w"}, http.NotFoundHandler(), t.Logf)
	if !errors.Is(err, ErrStuck) {
		t.Fatalf("got %v, want ErrStuck", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("took %s to give up", time.Since(start))
	}
}

func TestAWorkerFallsBackToTheNextAddressAndRemembersIt(t *testing.T) {
	cert, pin, err := LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	connected := make(chan string, 1)
	hub := &Hub{Auth: func(string, Hello) (string, error) { return "w", nil }, OnConnect: func(n string, _ Hello) { connected <- n }}
	ln, _ := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	mux := http.NewServeMux()
	mux.Handle(ConnectPath, hub)
	go (&http.Server{Handler: mux}).Serve(ln)
	defer ln.Close()
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadURL := "https://" + dead.Addr().String()
	dead.Close()
	good := "https://" + ln.Addr().String()

	remembered := make(chan string, 1)
	cfg := WorkerConfig{URL: deadURL, URLs: []string{deadURL, good}, Token: "t", Pin: pin, Name: "w",
		OnLink: func(u string) { remembered <- u }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Serve(ctx, cfg, Hello{Machine: "w"}, http.NotFoundHandler(), t.Logf)
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("never fell back to the address that answers")
	}
	if u := <-remembered; u != good {
		t.Fatalf("remembered %q", u)
	}
	if got := (WorkerConfig{URL: "a"}).Addresses(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("an old config's addresses: %v", got)
	}
}
