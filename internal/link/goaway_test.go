package link

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A worker shutting down to restart says so (an HTTP/2 GOAWAY) while a
// running job's stream still holds its connection open. A call on that link
// then fails as a link failure, not as the command's, and the link reads as
// disconnected at once, rather than once the job's stream ends.
func TestACallOnALinkGoingAwayIsALinkFailure(t *testing.T) {
	held := make(chan struct{})
	release := make(chan struct{})
	handler := Handler(map[string]Command{
		"hold": func(ctx context.Context, _ []string, _ io.Reader, out io.Writer) (any, error) {
			_, _ = io.WriteString(out, "x") // the stream is open
			close(held)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, nil
		},
		"echo": func(context.Context, []string, io.Reader, io.Writer) (any, error) { return 1, nil },
		"fail": func(context.Context, []string, io.Reader, io.Writer) (any, error) {
			return nil, errors.New("it broke")
		},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: handler, Protocols: new(http.Protocols)}
	srv.Protocols.SetUnencryptedHTTP2(true)
	go func() { _ = srv.Serve(ln) }()
	defer close(release)

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	cc, err := clientConn(conn)
	if err != nil {
		t.Fatal(err)
	}
	disconnected := make(chan string, 2)
	hub := &Hub{conns: map[string]*http.ClientConn{"tower": cc}, OnDisconnect: func(name string) { disconnected <- name }}

	if err := hub.Call(context.Background(), "tower", []string{"fail"}, nil, nil, nil); err == nil || LinkFailed(err) {
		t.Fatalf("the command's own error read as a link failure: %v", err)
	}
	if !hub.Connected("tower") {
		t.Fatal("a command's own error dropped the link")
	}

	go func() { _ = hub.Call(context.Background(), "tower", []string{"hold"}, nil, io.Discard, nil) }()
	<-held
	go func() { _ = srv.Shutdown(context.Background()) }() // GOAWAY; waits for "hold"

	var callErr error
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		callErr = hub.Call(context.Background(), "tower", []string{"echo"}, nil, nil, &n)
		if callErr != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond) // the GOAWAY isn't there yet
	}
	if callErr == nil {
		t.Fatal("calls kept working on a link going away")
	}
	if !LinkFailed(callErr) || !strings.HasPrefix(callErr.Error(), "tower: ") {
		t.Fatalf("a call on a link going away: %v (link failure %v)", callErr, LinkFailed(callErr))
	}
	if hub.Connected("tower") {
		t.Fatal("the link going away still reads as connected")
	}
	select {
	case name := <-disconnected:
		if name != "tower" {
			t.Fatalf("disconnected %q", name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no disconnect for the link going away")
	}
	if err := hub.Call(context.Background(), "tower", []string{"echo"}, nil, nil, nil); !LinkFailed(err) || !errors.Is(err, ErrNotConnected) {
		t.Fatalf("a call once the link was dropped: %v", err)
	}
}
