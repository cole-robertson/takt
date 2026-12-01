package coord

import (
	"strings"
	"testing"
)

// takt join checks the address with lines that carry no token: a probe
// mints none.
func TestJoinProbeMintsNoToken(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.linkPin, c.linkPort = "sha256//k=", "7743"
	lines, err := c.JoinCommand(JoinOptions{Probe: true})
	if err != nil || !strings.HasSuffix(lines.Sh, "--token probe") {
		t.Fatal(lines.Sh, err)
	}
	if n := len(c.tokens.load()); n != 0 {
		t.Fatalf("a probe minted %d tokens", n)
	}
	if _, err := c.JoinCommand(JoinOptions{}); err != nil || len(c.tokens.load()) != 1 {
		t.Fatalf("a join line mints one: %v %d", err, len(c.tokens.load()))
	}
}
