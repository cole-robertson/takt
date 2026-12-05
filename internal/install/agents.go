package install

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Teaching this machine's coding agents to use Takt: every install path
// (the installer's wizard, takt join, takt setup, a join line) writes the
// skill this build carries for each agent it finds here, registers
// Takt's MCP server with those whose CLI or documented config file can
// take it, and adds the hook (takt hook pre-tool) to those that run hooks
// before a shell command. It records what it added, so an update
// refreshes the skill and uninstalling removes exactly that and nothing
// the person set up.

// codingAgent is an agent Takt knows: where it looks for skills, how to
// tell it is installed here, and how to register an MCP server with it.
type codingAgent struct {
	key, name string
	skill     string   // skill directory, relative to home
	dirs      []string // config directories that say it is installed
	bins      []string // or binaries on the PATH
	mcpCLI    string   // its CLI that adds MCP servers ("" for none)
	mcpAdd    func(takt string) []string
	mcpGet    []string
	mcpRemove []string
	mcpJSON   string // or its documented mcp.json, relative to home
	hooks     string // the settings file its PreToolUse hooks live in, relative to home ("" for none)
}

var codingAgents = []codingAgent{
	{key: "claude", name: "Claude Code", skill: ".claude/skills/takt", dirs: []string{".claude"}, bins: []string{"claude"},
		mcpCLI: "claude", mcpAdd: func(t string) []string { return []string{"mcp", "add", "--scope", "user", "takt", "--", t, "mcp"} },
		mcpGet: []string{"mcp", "get", "takt"}, mcpRemove: []string{"mcp", "remove", "--scope", "user", "takt"},
		hooks: ".claude/settings.json"},
	{key: "codex", name: "Codex", skill: ".codex/skills/takt", dirs: []string{".codex"}, bins: []string{"codex"},
		mcpCLI: "codex", mcpAdd: func(t string) []string { return []string{"mcp", "add", "takt", "--", t, "mcp"} },
		mcpGet: []string{"mcp", "get", "takt"}, mcpRemove: []string{"mcp", "remove", "takt"},
		hooks: ".codex/hooks.json"}, // Codex runs it once the person trusts it (codextrust.go)
	{key: "cursor", name: "Cursor", skill: ".cursor/skills/takt", dirs: []string{".cursor"}, bins: []string{"cursor", "cursor-agent"},
		mcpJSON: ".cursor/mcp.json"},
	// Antigravity's CLI (agy) reads skills from ~/.gemini/config/skills.
	{key: "antigravity", name: "Antigravity", skill: ".gemini/config/skills/takt", dirs: []string{".gemini/antigravity-cli"}, bins: []string{"agy", "antigravity"}},
	// The shared skills folder other agents read (Codex among them).
	{key: "agents", name: "agents reading ~/.agents", skill: ".agents/skills/takt", dirs: []string{".agents", ".codex"}, bins: []string{"codex"}},
}

// SkillTargets maps agent names to the directory where they discover skills.
var SkillTargets = func() map[string]string {
	m := map[string]string{}
	for _, a := range codingAgents {
		m[a.key] = a.skill
	}
	return m
}()

// agentRecord is what Takt added for the agents here.
type agentRecord struct {
	Skills []string `json:"skills,omitempty"` // skill files written
	MCP    []string `json:"mcp,omitempty"`    // agents whose MCP server Takt registered
	Hooks  []string `json:"hooks,omitempty"`  // settings files Takt added its hook to
	Takt   string   `json:"takt,omitempty"`   // the takt they run
}

func agentRecordPath(home string) string {
	if dir, err := os.UserConfigDir(); err == nil && home == mustHome() {
		return filepath.Join(dir, "takt", "agents.json")
	}
	return filepath.Join(home, ".config", "takt", "agents.json")
}

func mustHome() string { h, _ := os.UserHomeDir(); return h }

func loadAgentRecord(home string) agentRecord {
	var r agentRecord
	if b, err := os.ReadFile(agentRecordPath(home)); err == nil {
		_ = json.Unmarshal(b, &r)
	}
	return r
}

func saveAgentRecord(home string, r agentRecord) error {
	p := agentRecordPath(home)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	return os.WriteFile(p, b, 0o644)
}

func (a codingAgent) installed(home string) bool {
	for _, d := range a.dirs {
		if fi, err := os.Stat(filepath.Join(home, d)); err == nil && fi.IsDir() {
			return true
		}
	}
	for _, b := range a.bins {
		if _, err := exec.LookPath(b); err == nil {
			return true
		}
	}
	return false
}

// AgentSetup is what SetupAgents or InstallAgents did: the agents that
// got the skill, and those that got Takt's MCP server and hooks too.
type AgentSetup struct {
	Skill []string // agent names
	MCP   []string
	Hook  []string
	Notes []string // what didn't work, and the command that does it

	SkillFiles []string // the skill files written
	HookFiles  []string // the settings files Takt's hooks are in
}

// Summary is one line for the installer's summary screen.
func (s AgentSetup) Summary() string {
	if len(s.Skill) == 0 {
		return "none found here (takt skill install adds the skill later)"
	}
	var parts []string
	for _, n := range s.Skill {
		got := []string{"skill"}
		if slices.Contains(s.MCP, n) {
			got = append(got, "MCP")
		}
		if slices.Contains(s.Hook, n) {
			got = append(got, "hook")
		}
		parts = append(parts, n+" ("+strings.Join(got, " + ")+")")
	}
	return strings.Join(parts, ", ")
}

// SetupAgents writes the skill for every coding agent installed under home,
// registers Takt's MCP server (takt mcp) with those that take one, and
// adds Takt's hooks to those that run hooks. It can run again: it rewrites
// the skill, leaves an MCP server named takt that is there already, and
// adds the hooks once.
func SetupAgents(home, takt string) (AgentSetup, error) {
	return InstallAgents(home, takt, AgentInstall{})
}

// AgentInstall is what InstallAgents sets up, and for which agents.
type AgentInstall struct {
	// Agents are the keys of the agents to set up (as ChosenAgents gives
	// them). Empty: every agent installed here. A named agent gets the skill
	// even when it isn't found; its MCP server and hooks need it installed.
	Agents []string
	NoMCP  bool // leave the MCP server out
	NoHook bool // leave the hooks out
}

// InstallAgents writes the skill, registers Takt's MCP server and adds
// Takt's hooks for the agents opts names, and records what it added for
// RemoveAgents. A skill folder holding a skill that isn't Takt's stays as
// it is.
func InstallAgents(home, takt string, opts AgentInstall) (AgentSetup, error) {
	var out AgentSetup
	rec := loadAgentRecord(home)
	rec.Takt = takt
	for _, a := range codingAgents {
		installed := a.installed(home)
		if len(opts.Agents) == 0 && !installed || len(opts.Agents) > 0 && !slices.Contains(opts.Agents, a.key) {
			continue
		}
		dst := filepath.Join(home, a.skill, "SKILL.md")
		if skillStatus(dst).State == StateForeign {
			out.Notes = append(out.Notes, dst+" holds a skill that isn't Takt's, so Takt left it; move it, then run takt skill install again")
		} else {
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return out, err
			}
			if err := os.WriteFile(dst, []byte(SkillMarkdown()), 0o644); err != nil {
				return out, err
			}
			if !slices.Contains(rec.Skills, dst) {
				rec.Skills = append(rec.Skills, dst)
			}
			out.Skill = append(out.Skill, a.name)
			out.SkillFiles = append(out.SkillFiles, dst)
		}
		if !installed {
			continue
		}
		if !opts.NoMCP {
			added, err := a.addMCP(home, takt)
			switch {
			case err != nil:
				out.Notes = append(out.Notes, a.name+": couldn't add Takt's MCP server ("+err.Error()+")")
			case added || slices.Contains(rec.MCP, a.key):
				out.MCP = append(out.MCP, a.name)
				if added && !slices.Contains(rec.MCP, a.key) {
					rec.MCP = append(rec.MCP, a.key)
				}
			}
		}
		if a.hooks != "" && !opts.NoHook {
			if note, err := addAgentHook(home, takt, a, &rec); err != nil {
				out.Notes = append(out.Notes, a.name+": couldn't add Takt's hooks ("+err.Error()+")")
			} else {
				out.Hook = append(out.Hook, a.name)
				out.HookFiles = append(out.HookFiles, filepath.Join(home, a.hooks))
				if note != "" {
					out.Notes = append(out.Notes, note)
				}
			}
		}
	}
	return out, saveAgentRecord(home, rec)
}

// addAgentHook adds Takt's hook to a's settings and records the file. note
// is what the person still has to do for the agent to run it ("" for
// nothing): Codex runs it only once they trust it.
func addAgentHook(home, takt string, a codingAgent, rec *agentRecord) (note string, err error) {
	p := filepath.Join(home, a.hooks)
	changed, err := AddHook(p, takt)
	if err != nil {
		return "", err
	}
	if !slices.Contains(rec.Hooks, p) {
		rec.Hooks = append(rec.Hooks, p)
	}
	if a.key == "codex" {
		note = codexTrustNote(home, changed)
	}
	return note, nil
}

// InstallHooks adds Takt's hook for the named agents (keys, as InstallSkill
// takes them) that are installed under home and run hooks, and records it
// for uninstall. It returns the files it added the hook to.
func InstallHooks(home, takt string, agents []string) (written, notes []string) {
	rec := loadAgentRecord(home)
	for _, a := range codingAgents {
		if a.hooks == "" || !slices.Contains(agents, a.key) || !a.installed(home) {
			continue
		}
		note, err := addAgentHook(home, takt, a, &rec)
		if err != nil {
			notes = append(notes, a.name+": couldn't add Takt's hook ("+err.Error()+")")
			continue
		}
		written = append(written, filepath.Join(home, a.hooks))
		if note != "" {
			notes = append(notes, note)
		}
	}
	if len(written) > 0 {
		if err := saveAgentRecord(home, rec); err != nil {
			notes = append(notes, err.Error())
		}
	}
	return written, notes
}

// addMCP registers takt mcp with a; added is false when it can't take one,
// or has a server named takt already.
func (a codingAgent) addMCP(home, takt string) (added bool, err error) {
	switch {
	case a.mcpCLI != "":
		if _, err := exec.LookPath(a.mcpCLI); err != nil {
			return false, nil
		}
		if runAgentCLI(a.mcpCLI, a.mcpGet...) == nil {
			return false, nil // one named takt is there: the person's, or ours from before
		}
		if err := runAgentCLI(a.mcpCLI, a.mcpAdd(takt)...); err != nil {
			return false, err
		}
		return true, nil
	case a.mcpJSON != "":
		return editMCPJSON(filepath.Join(home, a.mcpJSON), func(servers map[string]any) bool {
			if _, ok := servers["takt"]; ok {
				return false
			}
			servers["takt"] = map[string]any{"command": takt, "args": []string{"mcp"}}
			return true
		})
	}
	return false, nil
}

func runAgentCLI(bin string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

// editMCPJSON changes the mcpServers of an mcp.json (Cursor's format),
// keeping everything else in it; it writes only when change says so.
func editMCPJSON(path string, change func(servers map[string]any) bool) (bool, error) {
	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return false, errors.New(path + " isn't JSON Takt can read; add takt mcp there yourself")
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	if !change(servers) {
		return false, nil
	}
	doc["mcpServers"] = servers
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, append(b, '\n'), 0o644)
}

// RemoveAgents takes back what Takt added for the agents here: Takt's
// skill and hooks wherever they are, and the MCP servers Takt registered,
// never a skill, hook or server the person added. takt skill remove and
// takt uninstall run it.
func RemoveAgents(home string) (removed, notes []string) {
	rec := loadAgentRecord(home)
	hookFiles := slices.Clone(rec.Hooks)
	skills := slices.Clone(rec.Skills)
	for _, a := range codingAgents {
		if a.hooks != "" && !slices.Contains(hookFiles, filepath.Join(home, a.hooks)) {
			hookFiles = append(hookFiles, filepath.Join(home, a.hooks))
		}
		if p := filepath.Join(home, a.skill, "SKILL.md"); !slices.Contains(skills, p) {
			skills = append(skills, p)
		}
	}
	for _, p := range hookFiles {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if ok, err := RemoveHook(p); err != nil {
			notes = append(notes, err.Error())
		} else if ok {
			removed = append(removed, p+": Takt's hooks")
		}
	}
	for _, a := range codingAgents {
		if !slices.Contains(rec.MCP, a.key) {
			if a.installed(home) && a.mcpStatus(home).State == StateRegistered {
				notes = append(notes, a.name+"'s MCP server takt stays: Takt didn't register it ("+a.mcpRemoveHow(home)+" removes it)")
			}
			continue
		}
		switch {
		case a.mcpCLI != "":
			if _, err := exec.LookPath(a.mcpCLI); err != nil {
				notes = append(notes, a.name+" isn't here any more to remove Takt's MCP server from")
			} else if err := runAgentCLI(a.mcpCLI, a.mcpRemove...); err != nil {
				notes = append(notes, a.name+": couldn't remove Takt's MCP server ("+err.Error()+"): "+a.mcpCLI+" "+strings.Join(a.mcpRemove, " "))
			} else {
				removed = append(removed, a.name+"'s MCP server takt")
			}
		case a.mcpJSON != "":
			p := filepath.Join(home, a.mcpJSON)
			if ok, err := editMCPJSON(p, func(s map[string]any) bool { _, had := s["takt"]; delete(s, "takt"); return had }); err != nil {
				notes = append(notes, err.Error())
			} else if ok {
				removed = append(removed, p+": takt")
			}
		}
	}
	for _, f := range skills {
		switch skillStatus(f).State {
		case StateCurrent, StateOutdated:
		default:
			continue // none there, or a skill that isn't Takt's
		}
		if os.Remove(f) == nil {
			removed = append(removed, f)
		}
		_ = os.Remove(filepath.Dir(f))               // .../skills/takt
		_ = os.Remove(filepath.Dir(filepath.Dir(f))) // .../skills, if it held only Takt's
	}
	_ = os.Remove(agentRecordPath(home))
	return removed, notes
}

// mcpRemoveHow is the command or step that removes the MCP server named
// takt from a.
func (a codingAgent) mcpRemoveHow(home string) string {
	if a.mcpCLI != "" {
		return a.mcpCLI + " " + strings.Join(a.mcpRemove, " ")
	}
	return "deleting takt from " + filepath.Join(home, a.mcpJSON)
}

// RefreshSkills rewrites each Takt skill in an agent's folder with this
// build's, after an update, and adds the hooks a newer Takt has; it
// returns how many skills changed. A skill that isn't Takt's stays.
func RefreshSkills(home string) int {
	n := 0
	for _, a := range codingAgents {
		p := filepath.Join(home, a.skill, "SKILL.md")
		if skillStatus(p).State != StateOutdated {
			continue
		}
		if os.WriteFile(p, []byte(SkillMarkdown()), 0o644) == nil {
			n++
		}
	}
	refreshHooks(home)
	return n
}

// refreshHooks keeps the hooks of an agent that has Takt's pre-tool hook
// working after an update: it adds the session hook a Takt from before it
// lacks, running the same takt, and points hooks whose takt is gone (an
// install that moved, such as /usr/local/bin/takt replaced by a package's
// /usr/bin/takt) at the takt running now. A hook naming a bare takt, found
// on PATH, stays as it is.
func refreshHooks(home string) {
	for _, a := range codingAgents {
		if a.hooks == "" {
			continue
		}
		p := filepath.Join(home, a.hooks)
		progs, err := taktHookPrograms(p)
		if err != nil || progs[preToolHook] == "" {
			continue
		}
		prog := progs[preToolHook]
		moved := false
		for _, h := range []taktHook{preToolHook, sessionStartHook} {
			if hp := progs[h]; filepath.IsAbs(hp) && !fileExists(hp) {
				moved = true
			}
		}
		if moved {
			now := runningTakt()
			if b := filepath.Base(now); b != "takt" && b != "takt.exe" {
				continue // not a takt Takt would know its hooks by
			}
			prog = now
		} else if progs[sessionStartHook] != "" {
			continue
		}
		_, _ = AddHook(p, prog)
	}
}

// runningTakt is the path of the takt running now, or "" when it can't be
// told; a variable so tests can stand in for it.
var runningTakt = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
