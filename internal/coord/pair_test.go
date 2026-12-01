package coord

import (
	"strings"
	"testing"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// A machine that asks to join gets no token until someone approves its
// code; the token goes out once, and the machine's wishes wait for it.
func TestPairingNeedsApproval(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.linkPin = "sha256//coordinatorkey="
	off := false
	r, err := c.askPair(PairRequest{Machine: "laptop", OS: "linux", RunJobs: false, AutoSleep: true, Interactive: &off}, "192.168.1.20")
	if err != nil {
		t.Fatal(err)
	}
	if r.Code != PairCode(c.linkPin, r.ID) || PairCode("sha256//anotherkey=", r.ID) == r.Code {
		t.Fatalf("code %s isn't the key's", r.Code)
	}
	if a := c.pollPair(r.ID); a.State != "pending" || a.Token != "" {
		t.Fatalf("before approval: %+v", a)
	}
	if got := c.PendingPairs(); len(got) != 1 || got[0].Machine != "laptop" {
		t.Fatalf("pending %+v", got)
	}
	if _, err := c.DecidePair("ZZZ-ZZZ", true); err == nil {
		t.Fatal("approved a code nobody asked with")
	}
	if _, err := c.DecidePair(strings.ToLower(strings.ReplaceAll(r.Code, "-", "")), true); err != nil {
		t.Fatal(err)
	}
	a := c.pollPair(r.ID)
	if a.State != "approved" || a.Token == "" {
		t.Fatalf("after approval: %+v", a)
	}
	if again := c.pollPair(r.ID); again.Token != "" {
		t.Fatal("the token went out twice")
	}
	if name, err := c.tokens.auth(a.Token, link.Hello{Machine: "laptop"}); err != nil || name != "laptop" {
		t.Fatalf("the token doesn't join laptop: %q %v", name, err)
	}
	if m, ok, _ := c.store.GetMachine("laptop"); !ok || !m.AutoSleep || m.Interactive == nil || *m.Interactive {
		t.Fatalf("its wishes: %+v", m)
	}

	// Denied, and names that can't join.
	d, _ := c.askPair(PairRequest{Machine: "stranger"}, "10.0.0.9")
	if _, err := c.DecidePair(d.Code, false); err != nil {
		t.Fatal(err)
	}
	if a := c.pollPair(d.ID); a.State != "denied" || a.Token != "" {
		t.Fatalf("denied: %+v", a)
	}
	_ = c.store.UpsertMachine(model.Machine{Name: "tower"})
	for _, n := range []string{"tower", "Bad Name", "local"} {
		if _, err := c.askPair(PairRequest{Machine: n}, "x"); err == nil {
			t.Errorf("%q could ask to join", n)
		}
	}
}

// A join code carries what a worker needs, and nothing else reads as one.
func TestJoinCode(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.linkPin, c.linkPort = "sha256//k=", "7743"
	code, err := c.JoinCode(JoinOptions{})
	if err != nil || !strings.HasPrefix(code, "takt-join-") {
		t.Fatal(code, err)
	}
	cfg, err := ParseJoinCode(code)
	if err != nil || cfg.Pin != "sha256//k=" || cfg.Token == "" || cfg.URL == "" {
		t.Fatalf("%+v %v", cfg, err)
	}
	if _, err := ParseJoinCode("curl -fsSL x | sh"); err == nil {
		t.Fatal("a line read as a join code")
	}
}
