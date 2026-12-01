package coord

import (
	"context"
	"io"
	"runtime"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// serveLink starts c's link listener on a loopback port, once, and returns
// the port.
func serveLink(t *testing.T, c *Coordinator) string {
	t.Helper()
	c.mu.Lock()
	port := c.linkPort
	c.mu.Unlock()
	if port != "" {
		return port
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = c.ServeLink(ctx, "127.0.0.1:0") }()
	for i := 0; port == "" && i < 400; i++ {
		time.Sleep(5 * time.Millisecond)
		c.mu.Lock()
		port = c.linkPort
		c.mu.Unlock()
	}
	if port == "" {
		t.Fatal("the link port never came up")
	}
	return port
}

// linkWorker joins a worker named name to c, in this process, the way the
// worker service does: it dials c's link and answers its calls, running
// jobs on this machine. own makes it the coordinator's own machine, as
// takt setup joins it.
func linkWorker(t *testing.T, c *Coordinator, name string, own bool) {
	t.Helper()
	port := serveLink(t, c)
	mint := c.tokens.mint
	if own {
		mint = c.tokens.mintCoordinator
	}
	tok, err := mint()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := link.WorkerConfig{URL: "https://127.0.0.1:" + port, Token: tok, Pin: c.linkPin, Name: name}
	hello := link.Hello{Machine: name, Version: model.BuildVersion, OS: runtime.GOOS, Arch: runtime.GOARCH}
	go func() { _ = link.Serve(ctx, cfg, hello, link.Handler(testWorkerCalls(name)), func(string, ...any) {}) }()
	for i := 0; i < 2000; i++ {
		if m, ok, _ := c.store.GetMachine(name); ok && m.Online && c.hub.Connected(name) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s never came online", name)
}

func waitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// testWorkerCalls are a worker's calls that run and look at jobs. The rest
// change the machine itself (its settings, Interactive mode, sleep, VMs,
// its takt build): the machine running the tests isn't a test's to change,
// so a test worker answers them without doing anything.
func testWorkerCalls(name string) map[string]link.Command {
	jobs := map[string]bool{"probe": true, "start": true, "attach": true, "stop": true, "reap": true,
		"receive-bundle": true, "collect-artifacts": true}
	calls := worker.Calls(name)
	for k := range calls {
		if !jobs[k] {
			calls[k] = func(context.Context, []string, io.Reader, io.Writer) (any, error) { return nil, nil }
		}
	}
	return calls
}
