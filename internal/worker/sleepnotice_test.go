package worker

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestParsePrepareForSleep(t *testing.T) {
	for out, want := range map[string][2]bool{
		"b true\n":  {true, true},
		"b false\n": {false, true},
		"Received requested maximum number of signals, exiting.\nb true\n": {true, true},
		"":            {false, false},
		"s \"hello\"": {false, false},
	} {
		asleep, ok := parsePrepareForSleep(out)
		if asleep != want[0] || ok != want[1] {
			t.Errorf("parsePrepareForSleep(%q) = %v, %v; want %v, %v", out, asleep, ok, want[0], want[1])
		}
	}
}

// The worker holds off sleep while awake; told the machine is about to
// sleep, it reports that first and only then lets it sleep; once it woke,
// it holds off sleep again and reports that.
func TestFollowSleepReportsBeforeLettingTheMachineSleep(t *testing.T) {
	var mu sync.Mutex
	var steps []string
	note := func(s string) {
		mu.Lock()
		steps = append(steps, s)
		mu.Unlock()
	}
	hold := func() func() {
		note("hold")
		return func() { note("release") }
	}
	report := func(asleep bool) {
		if asleep {
			note("report asleep")
		} else {
			note("report awake")
		}
	}
	notices := make(chan bool)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		followSleep(ctx, notices, hold, report)
		close(done)
	}()
	notices <- true
	notices <- false
	close(notices)
	<-done
	want := []string{"hold", "report asleep", "release", "hold", "report awake", "release"}
	if !slices.Equal(steps, want) {
		t.Fatalf("steps %v, want %v", steps, want)
	}
}
