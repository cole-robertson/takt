package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

// The installed skill says which Takt wrote it: this build's version, not
// a number of its own, and nothing else changes.
func TestSkillCarriesTaktsVersion(t *testing.T) {
	old := model.BuildVersion
	model.BuildVersion = "9.8.7-test"
	t.Cleanup(func() { model.BuildVersion = old })
	name, version := skillMeta(SkillMarkdown())
	if name != "takt" || version != "9.8.7-test" {
		t.Fatalf("installed skill: name %q version %q", name, version)
	}
	_, repo := skillMeta(EmbeddedSkillMarkdown)
	want := strings.Replace(EmbeddedSkillMarkdown, `version: "`+repo+`"`, `version: "9.8.7-test"`, 1)
	if SkillMarkdown() != want {
		t.Fatal("stamping the version changed more than its line")
	}
}

// The skill in the repository carries the Claude Code plugin's version,
// so the plugin and the skill it ships agree.
func TestRepoSkillVersionIsThePlugins(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "plugins", "claude-code", ".claude-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var plugin struct{ Version string }
	if err := json.Unmarshal(b, &plugin); err != nil {
		t.Fatal(err)
	}
	if _, v := skillMeta(EmbeddedSkillMarkdown); v == "" || v != plugin.Version {
		t.Fatalf("SKILL.md says version %q, the plugin %q", v, plugin.Version)
	}
}

func TestInstallSkillTargets(t *testing.T) {
	home := t.TempDir()
	written, err := InstallSkill(home, []string{"claude,codex", "cursor"})
	if err != nil {
		t.Fatalf("InstallSkill: %v", err)
	}
	if len(written) != 3 {
		t.Fatalf("expected 3 files, got %v", written)
	}
	for _, p := range written {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if string(b) != SkillMarkdown() {
			t.Fatalf("content mismatch in %s", p)
		}
		if !strings.Contains(string(b), "--artifact") || !strings.Contains(string(b), "--env") {
			t.Fatalf("skill missing expected guidance in %s", p)
		}
	}

	if _, err := InstallSkill(home, []string{"bogus"}); err == nil {
		t.Fatalf("expected error for unknown agent")
	}
}

// Takt's notices about a project with no image send the agent to the
// skill, so it says how to create one, first.
func TestSkillOpensWithCreatingAnImage(t *testing.T) {
	image := strings.Index(EmbeddedSkillMarkdown, ".devcontainer/devcontainer.json")
	if image < 0 || image > strings.Index(EmbeddedSkillMarkdown, "## Send heavy work") {
		t.Fatal("the skill doesn't open with creating a .devcontainer")
	}
}

func TestClaudePluginSkillMatchesEmbedded(t *testing.T) {
	pluginSkill := filepath.Join("..", "..", "plugins", "claude-code", "skills", "takt", "SKILL.md")
	b, err := os.ReadFile(pluginSkill)
	if err != nil {
		t.Fatalf("read plugin skill: %v", err)
	}
	if string(b) != EmbeddedSkillMarkdown {
		t.Fatalf("plugins/claude-code/skills/takt/SKILL.md drifted from internal/install/SKILL.md")
	}
}

func TestClaudePluginRegistersTheHook(t *testing.T) {
	p := filepath.Join("..", "..", "plugins", "claude-code", "hooks", "hooks.json")
	if got := preToolCommands(t, p); len(got) != 1 || got[0] != "Bash: takt hook pre-tool" {
		t.Fatalf("plugin hooks: %q", got)
	}
	if got := sessionCommands(t, p); len(got) != 1 || got[0] != ": takt hook session-start" {
		t.Fatalf("plugin session hooks: %q", got)
	}
}
