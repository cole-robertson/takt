package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// takt init asks before it adds the repository's Takt files for agents,
// adds nothing without a yes, and only mentions them without a terminal.
func TestInitOffersProjectFilesForAgents(t *testing.T) {
	root := t.TempDir()
	skill := filepath.Join(root, ".claude", "skills", "takt", "SKILL.md")
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	projectAgents(root, false, strings.NewReader(""), false)
	if exists(skill) || exists(filepath.Join(root, "AGENTS.md")) {
		t.Fatal("added files without being asked")
	}
	projectAgents(root, false, strings.NewReader("n\n"), true)
	if exists(skill) {
		t.Fatal("added files after a no")
	}
	projectAgents(root, false, strings.NewReader("y\n"), true)
	if !exists(skill) || !exists(filepath.Join(root, "AGENTS.md")) {
		t.Fatal("a yes added nothing")
	}
	// --agents needs no answer, and changes nothing that is up to date.
	before, _ := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	projectAgents(root, true, strings.NewReader(""), false)
	if after, _ := os.ReadFile(filepath.Join(root, "AGENTS.md")); string(after) != string(before) {
		t.Fatal("rewrote an up-to-date AGENTS.md")
	}
}
