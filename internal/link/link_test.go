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
	cfg := WorkerConfig{URL: "https://" + ln.Addr().String(), Token: "good", Pin: pin, Name: "flow"}
	errc := make(chan error, 1)
	go func() { errc <- Serve(ctx, cfg, Hello{Machine: "flow"}, handler, t.Logf) }()

	select {
	case name := <-connected:
		if name != "flow" {
			t.Fatalf("connected as %q", name)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker never connected")
	}

	var out, errOut bytes.Buffer
	code, err := hub.Exec(context.Background(), "flow", []string{"echo", "hello"}, strings.NewReader("from stdin"), &out, &errOut)
	if err != nil || code != 3 || out.String() != "hello from stdin" || errOut.String() != "to stderr" {
		t.Fatalf("code=%d err=%v out=%q stderr=%q", code, err, out.String(), errOut.String())
	}
	if _, err := hub.Exec(context.Background(), "flow", []string{"rm", "-rf"}, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "doesn't run rm") {
		t.Fatalf("ran a command it shouldn't: %v", err)
	}
	if _, err := hub.Exec(context.Background(), "zenbook", []string{"echo"}, nil, nil, nil); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("exec on an unconnected machine: %v", err)
	}

	// A wrong pin is refused before any token is sent.
	bad := cfg
	bad.Pin = "sha256//AAAA"
	if err := serveOnce(ctx, bad, Hello{Machine: "flow"}, handler); err == nil || !strings.Contains(err.Error(), "doesn't match the pinned") {
		t.Fatalf("wrong pin: %v", err)
	}

	revoked = true
	hub.Drop("flow")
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
