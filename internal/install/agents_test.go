package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeAgentCLI is a claude or codex that keeps its MCP servers as files:
// mcp get, add and remove, and a log of each call.
const fakeAgentCLI = `#!/bin/sh
PATH=/usr/bin:/bin
d="$FAKE_AGENTS/$(basename "$0")"; mkdir -p "$d"
echo "$*" >>"$d/log"
[ "$1" = mcp ] || exit 2
case $2 in
  get) [ -f "$d/$3" ] ;;
  add) for a in "$@"; do last=$a; done; n=$3; [ "$3" = --scope ] && n=$5; echo "$*" >"$d/$n" ;;
  remove) n=$3; [ "$3" = --scope ] && n=$5; rm "$d/$n" ;;
esac
`

func agentsHome(t *testing.T, bins ...string) (home, state string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake agent CLIs are shell scripts")
	}
	home, state = t.TempDir(), t.TempDir()
	binDir := filepath.Join(state, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, b := range bins {
		if err := os.WriteFile(filepath.Join(binDir, b), []byte(fakeAgentCLI), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("PATH", binDir) // only the fakes: never a real agent on this machine
	t.Setenv("FAKE_AGENTS", state)
	return home, state
}

func TestSetupAgentsAndRemoveThem(t *testing.T) {
	home, state := agentsHome(t, "claude", "codex")
	// Antigravity is here by its folder.
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Cursor is here by its folder, with a server of the person's own.
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	mine := `{"mcpServers":{"mine":{"command":"mine"}},"other":1}`
	if err := os.WriteFile(filepath.Join(home, ".cursor", "mcp.json"), []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := SetupAgents(home, "/opt/takt")
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Summary(); !strings.Contains(got, "Claude Code (skill + MCP + hook)") || !strings.Contains(got, "Codex (skill + MCP + hook)") || !strings.Contains(got, "Cursor (skill + MCP)") || !strings.Contains(got, "Antigravity (skill)") {
		t.Fatalf("summary: %s (%v)", got, res.Notes)
	}
	for _, rel := range []string{".claude/skills/takt", ".codex/skills/takt", ".cursor/skills/takt", ".agents/skills/takt", ".gemini/config/skills/takt"} {
		if b, err := os.ReadFile(filepath.Join(home, rel, "SKILL.md")); err != nil || string(b) != SkillMarkdown() {
			t.Errorf("%s: %v", rel, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(state, "claude", "takt")); !strings.Contains(string(b), "add --scope user takt -- /opt/takt mcp") {
		t.Errorf("claude mcp add: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "codex", "takt")); !strings.Contains(string(b), "add takt -- /opt/takt mcp") {
		t.Errorf("codex mcp add: %q", b)
	}
	var doc map[string]any
	b, _ := os.ReadFile(filepath.Join(home, ".cursor", "mcp.json"))
	_ = json.Unmarshal(b, &doc)
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers["mine"] == nil || servers["takt"] == nil || doc["other"] == nil {
		t.Errorf("cursor mcp.json: %s", b)
	}

	for _, rel := range []string{".claude/settings.json", ".codex/hooks.json"} {
		if got := preToolCommands(t, filepath.Join(home, rel)); len(got) != 1 || got[0] != "Bash: /opt/takt hook pre-tool" {
			t.Errorf("%s: %q", rel, got)
		}
	}

	// Again: the same, and no second add.
	if _, err := SetupAgents(home, "/opt/takt"); err != nil {
		t.Fatal(err)
	}
	if got := preToolCommands(t, filepath.Join(home, ".claude", "settings.json")); len(got) != 1 {
		t.Errorf("hook added twice: %q", got)
	}
	if log, _ := os.ReadFile(filepath.Join(state, "claude", "log")); strings.Count(string(log), "mcp add") != 1 {
		t.Errorf("claude was asked to add twice:\n%s", log)
	}

	// An update with another skill: refreshed.
	stale := filepath.Join(home, ".claude", "skills", "takt", "SKILL.md")
	_ = os.WriteFile(stale, []byte(oldTaktSkill), 0o644)
	if n := RefreshSkills(home); n != 1 {
		t.Errorf("refreshed %d", n)
	}

	removed, notes := RemoveAgents(home)
	if len(notes) != 0 {
		t.Errorf("notes: %v", notes)
	}
	for _, a := range []string{"claude", "codex"} {
		if _, err := os.Stat(filepath.Join(state, a, "takt")); err == nil {
			t.Errorf("%s keeps Takt's MCP server", a)
		}
	}
	b, _ = os.ReadFile(filepath.Join(home, ".cursor", "mcp.json"))
	if strings.Contains(string(b), "takt") || !strings.Contains(string(b), "mine") {
		t.Errorf("cursor after removal: %s", b)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills")); err == nil {
		t.Errorf("the skill stays (removed %v)", removed)
	}
	for _, rel := range []string{".claude/settings.json", ".codex/hooks.json"} {
		if got := preToolCommands(t, filepath.Join(home, rel)); len(got) != 0 {
			t.Errorf("%s keeps the hook: %q", rel, got)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor")); err != nil {
		t.Error("removal took the agent's own folder")
	}
}

// An install from before the session hook has only the pre-tool hook: an
// update adds the session hook, running the same takt.
func TestRefreshAddsTheSessionHook(t *testing.T) {
	home, _ := agentsHome(t)
	takt := filepath.Join(t.TempDir(), "takt")
	_ = os.WriteFile(takt, nil, 0o755)
	settings := filepath.Join(home, ".claude", "settings.json")
	old := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"` + takt + ` hook pre-tool"}]}]}}`
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(settings, []byte(old), 0o644)
	RefreshSkills(home)
	if got := sessionCommands(t, settings); len(got) != 1 || got[0] != ": "+takt+" hook session-start" {
		t.Fatalf("session hooks: %q", got)
	}
	if got := preToolCommands(t, settings); len(got) != 1 || got[0] != "Bash: "+takt+" hook pre-tool" {
		t.Fatalf("pre-tool hooks: %q", got)
	}
	// No Takt hook at all: an update adds none.
	other := filepath.Join(home, ".codex", "hooks.json")
	_ = os.MkdirAll(filepath.Dir(other), 0o755)
	_ = os.WriteFile(other, []byte(`{"hooks":{}}`), 0o644)
	RefreshSkills(home)
	if b, _ := os.ReadFile(other); string(b) != `{"hooks":{}}` {
		t.Fatalf("added hooks no one asked for: %s", b)
	}
}

// An install that moved, such as /usr/local/bin/takt replaced by a
// package's /usr/bin/takt, leaves hooks naming a takt that is gone: an
// update points them at the takt running now, and leaves a bare takt alone.
func TestRefreshRepointsHooksWhoseTaktIsGone(t *testing.T) {
	home, _ := agentsHome(t)
	now := filepath.Join(t.TempDir(), "takt")
	_ = os.WriteFile(now, nil, 0o755)
	was := runningTakt
	runningTakt = func() string { return now }
	t.Cleanup(func() { runningTakt = was })
	gone := filepath.Join(t.TempDir(), "gone", "takt")
	settings := filepath.Join(home, ".claude", "settings.json")
	_ = os.MkdirAll(filepath.Dir(settings), 0o755)
	_ = os.WriteFile(settings, []byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"`+gone+` hook pre-tool"}]}],"SessionStart":[{"hooks":[{"type":"command","command":"`+gone+` hook session-start"}]}]}}`), 0o644)
	RefreshSkills(home)
	if got := preToolCommands(t, settings); len(got) != 1 || got[0] != "Bash: "+now+" hook pre-tool" {
		t.Fatalf("pre-tool hooks: %q", got)
	}
	if got := sessionCommands(t, settings); len(got) != 1 || got[0] != ": "+now+" hook session-start" {
		t.Fatalf("session hooks: %q", got)
	}
	bare := filepath.Join(home, ".codex", "hooks.json")
	_ = os.MkdirAll(filepath.Dir(bare), 0o755)
	_ = os.WriteFile(bare, []byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"takt hook pre-tool"}]}],"SessionStart":[{"hooks":[{"type":"command","command":"takt hook session-start"}]}]}}`), 0o644)
	before, _ := os.ReadFile(bare)
	RefreshSkills(home)
	if after, _ := os.ReadFile(bare); string(after) != string(before) {
		t.Fatalf("changed a bare takt's hooks: %s", after)
	}
}

// A takt server the person registered is theirs: Takt neither adds a
// second nor removes it.
func TestSetupAgentsLeavesThePersonsServer(t *testing.T) {
	home, state := agentsHome(t, "claude")
	if err := os.MkdirAll(filepath.Join(state, "claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(state, "claude", "takt"), []byte("theirs"), 0o644)
	if _, err := SetupAgents(home, "/opt/takt"); err != nil {
		t.Fatal(err)
	}
	RemoveAgents(home)
	if b, _ := os.ReadFile(filepath.Join(state, "claude", "takt")); string(b) != "theirs" {
		t.Errorf("the person's server: %q", b)
	}
}

// No agent here: nothing written.
func TestSetupAgentsFindsNone(t *testing.T) {
	home, _ := agentsHome(t)
	res, err := SetupAgents(home, "/opt/takt")
	if err != nil || len(res.Skill) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
		t.Error("made a .claude for an agent that isn't here")
	}
}
