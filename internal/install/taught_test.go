package install

import (
	"os"
	"path/filepath"
	"testing"
)

// The dashboard said "It already knows Takt" where the installer had found
// no agent: only a skill in place counts.
func TestSkillInstalled(t *testing.T) {
	home := t.TempDir()
	if SkillInstalled(home) {
		t.Fatal("no skill anywhere")
	}
	p := filepath.Join(home, SkillTargets["claude"], "SKILL.md")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte(SkillMarkdown()), 0o644)
	if !SkillInstalled(home) {
		t.Fatal("Claude Code's skill is in")
	}
}
