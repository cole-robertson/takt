package coord

import (
	"testing"
	"time"
)

// A drain no restart follows lifts itself after DrainHold; takt drain
// --cancel lifts it at once; an older drain's timer never lifts a newer one.
func TestDrainLiftsWithoutARestart(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	draining := func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.draining }

	c.mu.Lock()
	c.draining, c.drainGen = true, 1
	c.mu.Unlock()
	go c.liftDrainAfter(1, 50*time.Millisecond)
	waitFor(t, "the drain to lift", 2*time.Second, func() bool { return !draining() })

	c.mu.Lock()
	c.draining, c.drainGen = true, 2
	c.mu.Unlock()
	c.liftDrain(1, "an old drain's timer")
	if !draining() {
		t.Fatal("an old drain's timer lifted a newer drain")
	}
	c.liftDrain(2, "takt drain --cancel")
	if draining() {
		t.Fatal("cancel didn't lift the drain")
	}
}
