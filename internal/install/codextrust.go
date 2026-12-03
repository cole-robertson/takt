package install

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Codex (0.129 and later) runs a hook from hooks.json only once the person
// has trusted it, in Codex's startup review or /hooks. Codex keeps that
// trust in its config.toml as [hooks.state."<hooks.json>:pre_tool_use:<group>:<handler>"]
// trusted_hash = "sha256:...", a hash of its own normalized form of the hook.
// That hash and form are Codex's internals, not documented, so Takt never
// writes trust itself: it reads the state to tell the person whether Codex
// will run Takt's hook, and how to trust it when it won't.

// CodexTrust is whether Codex has trusted Takt's hook.
type CodexTrust int

const (
	CodexTrustUnknown CodexTrust = iota // Takt can't tell (an unreadable file)
	CodexNoHook                         // Takt's hook isn't in hooks.json
	CodexUntrusted                      // the hook is there, with no trust recorded
	CodexTrusted                        // Codex recorded trust for the hook in its place
	CodexDisabled                       // the person turned the hook off in Codex
)

// CodexTrustHow is how the person trusts Takt's hooks in Codex.
const CodexTrustHow = `start codex and choose "Trust all and continue" when it says hooks need review, or trust "takt hook pre-tool" and "takt hook session-start" in /hooks`

// codexHookTrust says whether Codex runs Takt's hooks, from Codex's
// hooks.json and config.toml under home: CodexNoHook when none of them is
// there, else the least trusted of those that are.
func codexHookTrust(home string) CodexTrust {
	worst := CodexNoHook
	rank := map[CodexTrust]int{CodexNoHook: 0, CodexTrusted: 1, CodexTrustUnknown: 2, CodexUntrusted: 3, CodexDisabled: 4}
	for _, th := range taktHooks {
		if t := codexHookTrustFor(home, th); rank[t] > rank[worst] {
			worst = t
		}
	}
	return worst
}

// codexEvent is Codex's name for a hook event in its trust keys.
var codexEvent = map[string]string{"PreToolUse": "pre_tool_use", "SessionStart": "session_start"}

// codexHookTrustFor reads Codex's hooks.json and config.toml under home
// and says whether Codex trusts Takt's hook th. A trust Codex recorded
// for an older form of the hook (Takt moved, so its command changed)
// still reads as trusted: telling the two apart needs Codex's own hash.
func codexHookTrustFor(home string, th taktHook) CodexTrust {
	hooksPath := filepath.Join(home, ".codex", "hooks.json")
	b, err := os.ReadFile(hooksPath)
	if os.IsNotExist(err) {
		return CodexNoHook
	} else if err != nil {
		return CodexTrustUnknown
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return CodexTrustUnknown
	}
	group, handler := -1, -1
	for g, grp := range doc.Hooks[th.event] {
		for h, hk := range grp.Hooks {
			if group < 0 && hookProgram(hk.Command, th.args) != "" {
				group, handler = g, h
			}
		}
	}
	if group < 0 {
		return CodexNoHook
	}

	var conf struct {
		Hooks struct {
			State map[string]struct {
				Enabled     *bool  `toml:"enabled"`
				TrustedHash string `toml:"trusted_hash"`
			} `toml:"state"`
		} `toml:"hooks"`
	}
	if _, err := toml.DecodeFile(filepath.Join(home, ".codex", "config.toml"), &conf); err != nil {
		if os.IsNotExist(err) {
			return CodexUntrusted
		}
		return CodexTrustUnknown
	}
	suffix := fmt.Sprintf(":%s:%d:%d", codexEvent[th.event], group, handler)
	for key, st := range conf.Hooks.State {
		src, ok := strings.CutSuffix(key, suffix)
		if !ok || !samePath(src, hooksPath) {
			continue
		}
		switch {
		case st.Enabled != nil && !*st.Enabled:
			return CodexDisabled
		case st.TrustedHash != "":
			return CodexTrusted
		}
	}
	return CodexUntrusted
}

// samePath says whether a and b name the same file, through symlinks
// (Codex keys its state by the path it resolved its home to).
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// codexTrustNote is the one line to tell the person after Takt added its
// hook to Codex (changed: the hook is new, or its command changed, so any
// trust Codex had for it no longer holds), or "" when Codex runs it.
func codexTrustNote(home string, changed bool) string {
	switch t := codexHookTrust(home); {
	case t == CodexDisabled:
		return "Codex: Takt's hooks are turned off in Codex, so Codex doesn't run them; turn them on again in /hooks"
	case t == CodexTrusted && !changed, t == CodexNoHook:
		return ""
	}
	return "Codex: Codex runs Takt's hooks only once you trust them: " + CodexTrustHow + " (until then Codex skips them, codex exec included)"
}

// HookCheck says, for each agent here that runs hooks, whether Takt's hook
// is in place and runs; ok is false when one of them won't run it.
func HookCheck(home string) (lines []string, ok bool) {
	ok = true
	for _, a := range codingAgents {
		if a.hooks == "" || !a.installed(home) {
			continue
		}
		p := filepath.Join(home, a.hooks)
		if !hasTaktHook(p) {
			ok = false
			lines = append(lines, a.name+": Takt's hooks aren't both in "+p+" (takt skill install --agents "+a.key+" adds them)")
			continue
		}
		if a.key != "codex" {
			lines = append(lines, a.name+": Takt's hooks are in "+p)
			continue
		}
		switch codexHookTrust(home) {
		case CodexTrusted:
			lines = append(lines, a.name+": Takt's hooks are in "+p+" and Codex trusts them (if Codex says they changed, trust them again in /hooks)")
		case CodexDisabled:
			ok = false
			lines = append(lines, a.name+": Takt's hooks are in "+p+" but turned off in Codex; turn them on again in /hooks")
		case CodexUntrusted:
			ok = false
			lines = append(lines, a.name+": Takt's hooks are in "+p+" but Codex hasn't trusted them, so they don't run: "+CodexTrustHow)
		default:
			lines = append(lines, a.name+": Takt's hooks are in "+p+"; Takt can't read Codex's config.toml to tell whether Codex trusts them (see /hooks in Codex)")
		}
	}
	return lines, ok
}

// hasTaktHook says whether the settings file at path holds both of
// Takt's hooks.
func hasTaktHook(path string) bool {
	progs, err := taktHookPrograms(path)
	return err == nil && len(progs) == len(taktHooks)
}
