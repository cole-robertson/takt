package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// The agents' hook: takt hook pre-tool, registered as a PreToolUse hook on
// the shell tool in Claude Code's ~/.claude/settings.json and Codex's
// ~/.codex/hooks.json (the same format). It is merged in beside the
// person's own hooks, added once, and taken out again on uninstall; Takt
// knows its own entry by its command, so it never touches another.

const hookArgs = "hook pre-tool"

// HookCommand is the command an agent runs for the hook.
func HookCommand(takt string) string {
	if strings.ContainsAny(takt, " \t'\"$`") {
		takt = `"` + strings.NewReplacer(`"`, `\"`, "$", `\$`, "`", "\\`").Replace(takt) + `"`
	}
	return takt + " " + hookArgs
}

func isTaktHook(cmd string) bool {
	cmd = strings.TrimSpace(cmd)
	if !strings.HasSuffix(cmd, " "+hookArgs) {
		return false
	}
	prog := strings.Trim(strings.TrimSpace(strings.TrimSuffix(cmd, hookArgs)), `"'`)
	base := strings.ToLower(prog[strings.LastIndexAny(prog, `\/`)+1:])
	return base == "takt" || base == "takt.exe"
}

// AddHook registers takt's hook in the settings file at path, keeping
// everything else in it. changed is false when it is there already.
func AddHook(path, takt string) (changed bool, err error) {
	cmd := HookCommand(takt)
	return editHooks(path, func(pre []any) ([]any, bool) {
		found, changed := false, false
		for _, g := range pre {
			group, _ := g.(map[string]any)
			hooks, _ := group["hooks"].([]any)
			for _, h := range hooks {
				entry, _ := h.(map[string]any)
				if c, _ := entry["command"].(string); entry != nil && isTaktHook(c) {
					found = true
					if c != cmd { // takt moved: point the hook at this one
						entry["command"] = cmd
						changed = true
					}
				}
			}
		}
		if found {
			return pre, changed
		}
		return append(pre, map[string]any{
			"matcher": "Bash",
			"hooks":   []any{map[string]any{"type": "command", "command": cmd, "timeout": 10}},
		}), true
	})
}

// RemoveHook takes takt's hook out of the settings file at path, and the
// groups and keys it leaves empty; the person's hooks stay.
func RemoveHook(path string) (removed bool, err error) {
	return editHooks(path, func(pre []any) ([]any, bool) {
		var kept []any
		removed := false
		for _, g := range pre {
			group, ok := g.(map[string]any)
			hooks, isList := group["hooks"].([]any)
			if !ok || !isList {
				kept = append(kept, g)
				continue
			}
			var keptHooks []any
			for _, h := range hooks {
				entry, _ := h.(map[string]any)
				if c, _ := entry["command"].(string); entry != nil && isTaktHook(c) {
					removed = true
					continue
				}
				keptHooks = append(keptHooks, h)
			}
			if len(keptHooks) == 0 && len(hooks) > 0 {
				continue
			}
			group["hooks"] = keptHooks
			kept = append(kept, group)
		}
		return kept, removed
	})
}

// editHooks changes the PreToolUse list of a settings file, writing it
// only when change says so. A file that isn't JSON is left alone.
func editHooks(path string, change func(pre []any) ([]any, bool)) (bool, error) {
	doc := map[string]any{}
	mode := os.FileMode(0o644)
	if b, err := os.ReadFile(path); err == nil {
		if len(bytes.TrimSpace(b)) > 0 {
			if err := json.Unmarshal(b, &doc); err != nil || doc == nil {
				return false, errors.New(path + " isn't JSON Takt can read; add the hook there yourself: " + hookArgs)
			}
		}
		if fi, err := os.Stat(path); err == nil {
			mode = fi.Mode().Perm()
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	hooks, ok := doc["hooks"].(map[string]any)
	if !ok {
		if doc["hooks"] != nil {
			return false, errors.New(path + ": hooks isn't an object Takt can read; add the hook there yourself")
		}
		hooks = map[string]any{}
	}
	pre, ok := hooks["PreToolUse"].([]any)
	if !ok && hooks["PreToolUse"] != nil {
		return false, errors.New(path + ": hooks.PreToolUse isn't a list Takt can read; add the hook there yourself")
	}
	pre, changed := change(pre)
	if !changed {
		return false, nil
	}
	if len(pre) == 0 {
		delete(hooks, "PreToolUse")
	} else {
		hooks["PreToolUse"] = pre
	}
	if len(hooks) == 0 {
		delete(doc, "hooks")
	} else {
		doc["hooks"] = hooks
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep the person's && and > as they wrote them
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, buf.Bytes(), mode)
}
