package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

const oldTaktSkill = "---\nname: takt\nmetadata:\n  version: \"0.0.9\"\n---\n\n# Work with Takt\n"

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeTakt is a takt program under home for hooks to point at: status
// checks that a hook's takt is there.
func fakeTakt(t *testing.T, home string) string {
	t.Helper()
	p := filepath.Join(home, "bin", "takt")
	write(t, p, "#!/bin/sh\n")
	return p
}

// statusHome is a home with Claude Code set up in full, Codex with an old
// skill, no MCP server and hooks it hasn't trusted, Antigravity with a
// skill of the person's own in Takt's place, and no Cursor.
func statusHome(t *testing.T) (home, takt string) {
	t.Helper()
	old := model.BuildVersion
	model.BuildVersion = "0.1.0"
	t.Cleanup(func() { model.BuildVersion = old })
	home, state := agentsHome(t)
	takt = filepath.Join(state, "bin", "takt")
	write(t, takt, "#!/bin/sh\n")
	for _, d := range []string{".claude", ".codex", ".gemini/antigravity-cli"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := InstallAgents(home, takt, AgentInstall{Agents: []string{"claude", "agents"}}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"takt":{"type":"stdio","command":"takt","args":["mcp"]}}}`)
	write(t, filepath.Join(home, ".codex", "skills", "takt", "SKILL.md"), oldTaktSkill)
	if _, err := AddHook(filepath.Join(home, ".codex", "hooks.json"), takt); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, ".gemini", "config", "skills", "takt", "SKILL.md"), "---\nname: my-takt-notes\n---\nmine\n")
	return home, takt
}

func TestSkillStatus(t *testing.T) {
	home, _ := statusHome(t)
	r := CheckAgents(home, "")
	want := `Claude Code (found)
  skill   current      ~/.claude/skills/takt/SKILL.md
  mcp     registered   ~/.claude.json
  hook    current      ~/.claude/settings.json
Codex (found)
  skill   outdated     ~/.codex/skills/takt/SKILL.md: from Takt 0.0.9; this is Takt 0.1.0
  mcp     missing      ~/.codex/config.toml
  hook    untrusted    ~/.codex/hooks.json: Codex runs them once you trust them in /hooks
Cursor (not found)
Antigravity (found)
  skill   foreign      ~/.gemini/config/skills/takt/SKILL.md: not Takt's skill; Takt leaves it alone
  mcp     unsupported  Takt can't register its MCP server with Antigravity; the skill works without it
  hook    unsupported  Antigravity runs no hook before a shell command
Agents reading ~/.agents (found)
  skill   current      ~/.agents/skills/takt/SKILL.md
Run takt skill install to install or update.
Codex runs Takt's hooks only once you trust them: ` + CodexTrustHow + `.
`
	if got := r.Format(home); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if r.OK {
		t.Error("ok with a missing MCP server")
	}
	b, _ := json.Marshal(r)
	for _, s := range []string{`"key":"codex"`, `"kind":"skill","state":"outdated"`, `"version":"0.0.9"`, `"found":false`} {
		if !strings.Contains(string(b), s) {
			t.Errorf("JSON lacks %s: %s", s, b)
		}
	}
}

// takt hook check reads the same states.
func TestHookCheckReadsTheStatus(t *testing.T) {
	home, _ := statusHome(t)
	lines, ok := HookCheck(home)
	if ok || len(lines) != 2 || !strings.Contains(lines[0], "Claude Code: Takt's hooks are in") || !strings.Contains(lines[1], "hasn't trusted them") {
		t.Fatalf("%v %q", ok, lines)
	}
}

// Everything set up: one line says so, and status is OK.
func TestSkillStatusAllSet(t *testing.T) {
	old := model.BuildVersion
	model.BuildVersion = "0.1.0"
	t.Cleanup(func() { model.BuildVersion = old })
	home, state := agentsHome(t)
	takt := filepath.Join(state, "bin", "takt")
	write(t, takt, "#!/bin/sh\n")
	_ = os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	if _, err := InstallAgents(home, takt, AgentInstall{}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"takt":{"command":"/usr/bin/takt","args":["mcp"]}}}`)
	r := CheckAgents(home, "")
	if !r.OK || len(r.Fixes) != 0 || !strings.HasSuffix(r.Format(home), "Takt is set up for every agent found here.\n") {
		t.Fatalf("%+v\n%s", r, r.Format(home))
	}

	// The hooks' takt is gone: outdated, and install points them at this one.
	if err := os.Remove(takt); err != nil {
		t.Fatal(err)
	}
	if it := CheckAgents(home, "").Agents[0].Items[2]; it.State != StateOutdated || !strings.Contains(it.Detail, "isn't there") {
		t.Fatalf("hook %+v", it)
	}
	// A server named takt that runs something else is the person's.
	write(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"takt":{"command":"node","args":["takt.js"]}}}`)
	if it := CheckAgents(home, "").Agents[0].Items[1]; it.State != StateForeign || !strings.Contains(it.Detail, "node takt.js") {
		t.Fatalf("mcp %+v", it)
	}
}

func TestSkillStatusFindsNoAgent(t *testing.T) {
	home, _ := agentsHome(t)
	r := CheckAgents(home, "")
	if !r.OK || !strings.Contains(r.Format(home), "No coding agent found here.") {
		t.Fatalf("%s", r.Format(home))
	}
}

// takt skill remove takes Takt's skill and hooks from every agent, even
// ones takt skill install wrote without a record, and leaves what is the
// person's: a skill of their own, and an MCP server Takt didn't register.
func TestSkillRemove(t *testing.T) {
	home, _ := statusHome(t)
	_ = os.Remove(agentRecordPath(home))
	removed, notes := RemoveAgents(home)
	for _, p := range []string{".claude/skills/takt/SKILL.md", ".codex/skills/takt/SKILL.md", ".agents/skills/takt/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(home, p)); err == nil {
			t.Errorf("%s stays (removed %q)", p, removed)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "skills", "takt", "SKILL.md")); err != nil {
		t.Error("removed the person's own skill")
	}
	for _, p := range []string{".claude/settings.json", ".codex/hooks.json"} {
		if got := append(preToolCommands(t, filepath.Join(home, p)), sessionCommands(t, filepath.Join(home, p))...); len(got) != 0 {
			t.Errorf("%s keeps %q", p, got)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "Claude Code's MCP server takt stays") || !strings.Contains(notes[0], "claude mcp remove --scope user takt") {
		t.Errorf("notes %q", notes)
	}
	r := CheckAgents(home, "")
	if got := r.Agents[0].Items[0].State; got != StateMissing {
		t.Errorf("after remove, Claude Code's skill is %s", got)
	}
}

// An install leaves a skill that isn't Takt's where it is, and says so;
// an update doesn't touch it either.
func TestInstallLeavesAForeignSkill(t *testing.T) {
	home, takt := statusHome(t)
	theirs := filepath.Join(home, ".gemini", "config", "skills", "takt", "SKILL.md")
	res, err := InstallAgents(home, takt, AgentInstall{})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(theirs); !strings.Contains(string(b), "mine") {
		t.Fatalf("overwrote it: %s", b)
	}
	if len(res.Notes) == 0 || !strings.Contains(strings.Join(res.Notes, "\n"), theirs+" holds a skill that isn't Takt's") {
		t.Fatalf("notes %q", res.Notes)
	}
	RefreshSkills(home)
	if b, _ := os.ReadFile(theirs); !strings.Contains(string(b), "mine") {
		t.Fatalf("an update overwrote it: %s", b)
	}
	if got := skillStatus(filepath.Join(home, ".codex", "skills", "takt", "SKILL.md")).State; got != StateCurrent {
		t.Errorf("codex skill after install: %s", got)
	}
}
