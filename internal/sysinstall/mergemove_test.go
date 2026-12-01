package sysinstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The Mac mini's case: moving back from the system install found the
// person's Takt folder holding agents.json and interactive, written while
// Takt ran for the whole machine. They merge: the person's agents.json
// stays, the worker's interactive wins, and the worker's identity moves in.
func TestMoveBackMergesThePersonsOwnFiles(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "takt")
	writeFiles(t, src, map[string]string{"worker.key": "key", "worker.json": `{"name":"mac-mini"}`, "interactive": "on", "logs/job.log": "log", "coord.sock": ""})
	writeFiles(t, dst, map[string]string{"agents.json": `{"skills":["x"]}`, "interactive": "off"})
	if c := mergeConflicts(src, dst, personFolderRules); len(c) != 0 {
		t.Fatalf("conflicts %v", c)
	}
	if err := mergeMove(src, dst, personFolderRules); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"worker.key": "key", "worker.json": `{"name":"mac-mini"}`, "interactive": "on", "agents.json": `{"skills":["x"]}`, "logs/job.log": "log"} {
		if b, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v, want %q", name, b, err, want)
		}
	}
	if exists(src) {
		t.Fatal("the system install's state is still there")
	}
	if exists(filepath.Join(dst, "coord.sock")) {
		t.Fatal("the socket came along")
	}
}

// A real conflict (a worker key or config both sides hold) stops the move
// before anything moves, naming the files.
func TestMoveBackRefusesARealConflict(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeFiles(t, src, map[string]string{"worker.key": "system", "worker.json": "s", "logs/a.log": "a"})
	writeFiles(t, dst, map[string]string{"worker.key": "old", "agents.json": "x", "logs/a.log": "b"})
	c := mergeConflicts(src, dst, personFolderRules)
	if strings.Join(c, " ") != filepath.Join("logs", "a.log")+" worker.key" {
		t.Fatalf("conflicts %v", c)
	}
	err := conflictError(dst, c)
	if !strings.Contains(err.Error(), "worker.key") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("error: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(src, "worker.key")); string(b) != "system" {
		t.Fatal("something moved")
	}
}
