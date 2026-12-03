package coord

import (
	"context"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// What a failed job's log shows it lacked, as the flag to run it again
// with: swift test under --feature darwin without Xcode.
func TestFailHintsSayXCTestNeedsXcode(t *testing.T) {
	log := "error: no such module 'XCTest'\n"
	darwin := model.Job{Needs: model.Needs{Features: []string{"darwin"}}}
	if h := failHints(darwin, log); len(h) != 1 || !strings.Contains(h[0], "--feature xcode") {
		t.Fatalf("hints %q", h)
	}
	xcode := model.Job{Needs: model.Needs{Features: []string{"xcode"}}}
	if h := failHints(xcode, log); len(h) != 0 {
		t.Fatalf("it had Xcode: %q", h)
	}
	if h := failHints(darwin, "error: tests failed\n"); len(h) != 0 {
		t.Fatalf("another failure: %q", h)
	}
	// xcodebuild itself, missing from the command line tools.
	for _, log := range []string{
		"bash: xcodebuild: command not found\n",
		"xcode-select: error: tool 'xcodebuild' requires Xcode, but active developer directory '/Library/Developer/CommandLineTools' is a command line tools instance\n",
	} {
		if h := failHints(darwin, log); len(h) != 1 || !strings.HasPrefix(h[0], "xcodebuild comes with Xcode") || !strings.Contains(h[0], "--feature xcode") {
			t.Fatalf("%q: hints %q", log, h)
		}
	}
}

// The hint reaches the job's result, where takt run, takt wait and MCP
// wait print it.
func TestAFailedJobCarriesItsHint(t *testing.T) {
	hostJobs(t)
	stateDir := socketDir(t)
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	linkWorker(t, c, "workstation", true)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go func() { _ = c.ServeUnix(ctx) }()
	time.Sleep(100 * time.Millisecond)
	client := NewClient(stateDir)
	j, err := client.Submit(ctx, model.Job{Command: `echo "Sources/AppTests/AppTests.swift:1:8: error: no such module 'XCTest'"; exit 1`, Kind: "swift-test",
		Priority: model.PriorityCheck, Needs: model.Needs{Cores: 1, MemMB: 128}})
	if err != nil {
		t.Fatal(err)
	}
	done, err := client.Wait(ctx, j.ID)
	if err != nil || done.State != model.StateFailed {
		t.Fatalf("%+v %v", done, err)
	}
	if len(done.FailHints) != 1 || !strings.Contains(done.FailHints[0], "--feature xcode") {
		t.Fatalf("hints %q", done.FailHints)
	}
}
