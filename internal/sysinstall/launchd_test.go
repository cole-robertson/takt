package sysinstall

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
)

func TestDaemonPlist(t *testing.T) {
	sys := paths.SystemLayout("darwin")
	w := DaemonPlist(sys, WorkerLabel, []string{"worker", "serve"})
	for _, want := range []string{
		"<key>Label</key><string>now.takt.worker</string>",
		"<array><string>/usr/local/lib/takt/takt</string><string>worker</string><string>serve</string></array>",
		"<key>UserName</key><string>takt</string>",
		"<key>GroupName</key><string>takt</string>",
		// Kept alive only while joined: removed, it stays stopped.
		"<key>KeepAlive</key><dict><key>PathState</key><dict><key>/var/db/takt/state/worker.json</key><true/></dict></dict>",
		"<key>HOME</key><string>/var/db/takt</string>",
		"<string>/var/db/takt/state/worker.log</string>",
		"Its log: /var/db/takt/state/worker.log",
		"More: https://takt.now/how-it-works/ -->",
	} {
		if !strings.Contains(w, want) {
			t.Errorf("the worker's plist lacks %s:\n%s", want, w)
		}
	}
	c := DaemonPlist(sys, CoordinatorLabel, []string{"serve"})
	if !strings.Contains(c, "<key>KeepAlive</key><true/>") || !strings.Contains(c, "coordinator.log") {
		t.Errorf("coordinator plist:\n%s", c)
	}
	// Well-formed XML, with what a name could hold escaped.
	odd := sys
	odd.Home = "/var/db/a&b"
	if err := xml.Unmarshal([]byte(DaemonPlist(odd, WorkerLabel, []string{"<x>"})), new(struct{})); err != nil {
		t.Errorf("not XML: %v", err)
	}
}

func TestFreeID(t *testing.T) {
	users := parseDsclIDs("_www 70\nroot 0\n_x 200\nann 501\n")
	groups := parseDsclIDs("staff 20\n_y 201\nbad\n")
	if id, ok := freeID(users, groups, 200, 400); !ok || id != 202 {
		t.Fatalf("got %d %v", id, ok)
	}
	if _, ok := freeID(map[int]bool{1: true}, nil, 1, 1); ok {
		t.Fatal("found a free id in a full range")
	}
}

func TestRebaseSymlinks(t *testing.T) {
	root := t.TempDir()
	oldTart, newTart := filepath.Join(root, "old"), filepath.Join(root, "new")
	if err := os.MkdirAll(filepath.Join(newTart, "cache", "OCIs", "sha256:1"), 0o755); err != nil {
		t.Fatal(err)
	}
	tag := filepath.Join(newTart, "cache", "OCIs", "latest")
	if err := os.Symlink(filepath.Join(oldTart, "cache", "OCIs", "sha256:1"), tag); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(newTart, "rel")
	if err := os.Symlink("cache", rel); err != nil {
		t.Fatal(err)
	}
	if err := rebaseSymlinks(newTart, oldTart, newTart); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(tag); got != filepath.Join(newTart, "cache", "OCIs", "sha256:1") {
		t.Errorf("tag points at %s", got)
	}
	if got, _ := os.Readlink(rel); got != "cache" {
		t.Errorf("a relative link changed: %s", got)
	}
}
