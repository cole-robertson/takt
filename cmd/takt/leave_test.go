package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/link"
)

// takt uninstall on a worker ends saying whether its coordinator forgot
// the machine, and when it couldn't be told, the exact takt remove line,
// never a placeholder.
func TestGoneLine(t *testing.T) {
	cfg := link.WorkerConfig{URL: "https://coord-box.local:7743", Name: "fresh-worker"}
	if got := goneLine(cfg, false, nil); got != "takt: Takt is gone from this machine." {
		t.Errorf("not a worker: %q", got)
	}
	if got := goneLine(cfg, true, nil); !strings.Contains(got, "coord-box.local forgot fresh-worker") {
		t.Errorf("told: %q", got)
	}
	got := goneLine(cfg, true, errors.New("no route to host"))
	if !strings.Contains(got, "takt remove fresh-worker there") || !strings.Contains(got, "coord-box.local") || strings.Contains(got, "<machine>") {
		t.Errorf("couldn't tell: %q", got)
	}
}

// A whole-machine uninstall removes a person's ~/.local/bin/takt whatever
// put it there (a link, or a program an update's installer wrote over it),
// never another tool of that name, and their Takt config.
func TestPersonLeftovers(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := personLeftovers(home, "linux"); len(got) != 0 {
		t.Fatalf("nothing there, yet %v", got)
	}
	write := func(body string) {
		_ = os.Remove(filepath.Join(bin, "takt"))
		if err := os.WriteFile(filepath.Join(bin, "takt"), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("#!/bin/sh\necho another tool\n")
	if got := personLeftovers(home, "linux"); len(got) != 0 {
		t.Errorf("another tool named takt: %v", got)
	}
	write("\x7fELF...takt.now/takt/cmd/takt...")
	if got := personLeftovers(home, "linux"); len(got) != 1 || got[0] != filepath.Join(bin, "takt") {
		t.Errorf("an update's program: %v", got)
	}
	_ = os.Remove(filepath.Join(bin, "takt"))
	if err := os.Symlink("/usr/local/bin/takt", filepath.Join(bin, "takt")); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, ".config", "takt")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	got := personLeftovers(home, "linux")
	if len(got) != 2 || got[0] != filepath.Join(bin, "takt") || got[1] != cfg {
		t.Errorf("the link and the config: %v", got)
	}
}

// A coordinator on this machine goes with the uninstall: nobody is left to
// tell, and the uninstall shouldn't end on a connection error to itself.
func TestCoordinatorHere(t *testing.T) {
	for url, want := range map[string]bool{
		"https://127.0.0.1:7743": true, "https://localhost:7743": true, "https://[::1]:7743": true,
		"https://192.168.1.20:7743": false, "https://chalk.local:7743": false, "": false,
	} {
		if got := coordinatorHere(link.WorkerConfig{URL: url}); got != want {
			t.Errorf("%q: got %v, want %v", url, got, want)
		}
	}
}
