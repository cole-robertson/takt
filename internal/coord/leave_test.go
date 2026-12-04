package coord

import (
	"testing"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// takt uninstall on a worker tells its coordinator, which forgets the
// machine as takt remove would, instead of listing it offline for good.
// Only a joined machine's own token may, and the coordinator's own machine
// never leaves this way.
func TestAWorkerThatUninstallsLeavesTheFleet(t *testing.T) {
	c, err := New(Config{StateDir: socketDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	port := serveLink(t, c)
	join := func(name string, own bool) link.WorkerConfig {
		mint := c.tokens.mint
		if own {
			mint = c.tokens.mintCoordinator
		}
		tok, err := mint()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.tokens.auth(tok, link.Hello{Machine: name}); err != nil {
			t.Fatal(err)
		}
		if err := c.store.UpsertMachine(model.Machine{Name: name}); err != nil {
			t.Fatal(err)
		}
		return link.WorkerConfig{URL: "https://127.0.0.1:" + port, Token: tok, Pin: c.linkPin, Name: name}
	}
	spare, own := join("spare", false), join("box", true)

	if err := worker.LeaveFleet(link.WorkerConfig{URL: spare.URL, Token: "not-a-token", Pin: spare.Pin}); err == nil {
		t.Fatal("an unknown token made a machine leave")
	}
	if err := worker.LeaveFleet(own); err == nil {
		t.Fatal("the coordinator's own machine left its fleet")
	}
	if _, ok, _ := c.store.GetMachine("box"); !ok {
		t.Fatal("the coordinator's own machine is gone")
	}
	if err := worker.LeaveFleet(spare); err != nil {
		t.Fatalf("leave: %v", err)
	}
	if _, ok, _ := c.store.GetMachine("spare"); ok {
		t.Fatal("the machine that left is still listed")
	}
	if c.tokens.machineFor(spare.Token) != "" {
		t.Fatal("the machine that left still has a token")
	}
}
