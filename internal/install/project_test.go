package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupProject(t *testing.T) {
	root := filepath.Join(t.TempDir(), "webapp")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if CheckProject(root) != nil {
		t.Fatal("a repository with nothing of Takt's has a project status")
	}
	mine := "# Agents\n\nUse tabs."
	write(t, filepath.Join(root, "AGENTS.md"), mine)

	changed, notes, err := SetupProject(root)
	if err != nil || len(notes) != 0 || len(changed) != 2 {
		t.Fatalf("changed %q notes %q err %v", changed, notes, err)
	}
	skill, _ := os.ReadFile(filepath.Join(root, ".claude", "skills", "takt", "SKILL.md"))
	if name, _ := skillMeta(string(skill)); name != "takt" || !strings.Contains(string(skill), "takt skill print") {
		t.Fatalf("skill pointer:\n%s", skill)
	}
	md, _ := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if !strings.HasPrefix(string(md), mine+"\n\n"+agentsMDStart+"\n## Takt\n") || !strings.Contains(string(md), `takt run --name "webapp: <what>"`) {
		t.Fatalf("AGENTS.md:\n%s", md)
	}
	st := CheckProject(root)
	if st == nil || st.Items[0].State != StateCurrent || st.Items[1].State != StateCurrent {
		t.Fatalf("status %+v", st)
	}

	// Again: nothing changes.
	if changed, _, _ := SetupProject(root); len(changed) != 0 {
		t.Fatalf("changed again: %q", changed)
	}

	// An older section is replaced in place; the person's text around it stays.
	old := mine + "\n\n" + agentsMDStart + "\n## Takt\n\nold words\n" + agentsMDEnd + "\n\n## More\n\nmine too\n"
	write(t, filepath.Join(root, "AGENTS.md"), old)
	if got := CheckProject(root).Items[1]; got.State != StateOutdated {
		t.Fatalf("old section: %+v", got)
	}
	r := CheckAgents(t.TempDir(), root)
	if r.OK || !strings.Contains(r.Format(""), "This repository ("+root+")\n  skill   current      .claude/skills/takt/SKILL.md\n  section outdated     AGENTS.md: differs from the section this Takt writes\n") ||
		!strings.Contains(strings.Join(r.Fixes, "\n"), "takt init --agents") {
		t.Fatalf("report:\n%s", r.Format(""))
	}
	if changed, _, _ := SetupProject(root); len(changed) != 1 {
		t.Fatalf("changed %q", changed)
	}
	md, _ = os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if strings.Contains(string(md), "old words") || !strings.HasSuffix(string(md), agentsMDEnd+"\n\n## More\n\nmine too\n") || strings.Count(string(md), agentsMDStart) != 1 {
		t.Fatalf("AGENTS.md:\n%s", md)
	}
}

// A skill of the team's own where Takt's pointer would go stays.
func TestSetupProjectLeavesAForeignSkill(t *testing.T) {
	root := t.TempDir()
	theirs := filepath.Join(root, ".claude", "skills", "takt", "SKILL.md")
	write(t, theirs, "---\nname: deploy-notes\n---\nours\n")
	changed, notes, err := SetupProject(root)
	if err != nil || len(changed) != 1 || len(notes) != 1 || !strings.Contains(notes[0], "isn't Takt's") {
		t.Fatalf("changed %q notes %q err %v", changed, notes, err)
	}
	if b, _ := os.ReadFile(theirs); !strings.Contains(string(b), "ours") {
		t.Fatalf("overwrote it: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "AGENTS.md")); !strings.HasPrefix(string(b), agentsMDStart) {
		t.Fatalf("new AGENTS.md: %s", b)
	}
}
