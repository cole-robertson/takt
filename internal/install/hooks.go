package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// The agents' hooks, in Claude Code's ~/.claude/settings.json and Codex's
// ~/.codex/hooks.json (the same format):
//
//   - takt hook pre-tool, a PreToolUse hook on the shell tool, moves heavy
//     commands into Takt jobs;
//   - takt hook session-start, a SessionStart hook, protects the session
//     and tells the agent whether the fleet is ready and the project has
//     an image.
//
// They are merged in beside the person's own hooks, added once, and taken
// out again on uninstall; Takt knows its own entries by their command, so
// it never touches another.

// taktHook is one of Takt's hooks: the event it runs on, the takt
// arguments it runs, and its matcher ("" for none).
type taktHook struct{ event, args, matcher string }

var (
	preToolHook      = taktHook{"PreToolUse", "hook pre-tool", "Bash"}
	sessionStartHook = taktHook{"SessionStart", "hook session-start", ""}
	taktHooks        = []taktHook{preToolHook, sessionStartHook}
)

const hookArgs = "hook pre-tool"

// HookCommand is the command an agent runs for the pre-tool hook.
func HookCommand(takt string) string { return hookCommand(takt, preToolHook.args) }

// SessionHookCommand is the command an agent runs for the session hook.
func SessionHookCommand(takt string) string { return hookCommand(takt, sessionStartHook.args) }

func hookCommand(takt, args string) string {
	if strings.ContainsAny(takt, " \t'\"$`") {
		takt = `"` + strings.NewReplacer(`"`, `\"`, "$", `\$`, "`", "\\`").Replace(takt) + `"`
	}
	return takt + " " + args
}

// isTaktHook says whether cmd is Takt's pre-tool hook.
func isTaktHook(cmd string) bool { return hookProgram(cmd, preToolHook.args) != "" }

// hookProgram is the takt that cmd runs as the hook with args, or "" when
// cmd isn't that hook.
func hookProgram(cmd, args string) string {
	cmd = strings.TrimSpace(cmd)
	if !strings.HasSuffix(cmd, " "+args) {
		return ""
	}
	prog := strings.Trim(strings.TrimSpace(strings.TrimSuffix(cmd, args)), `"'`)
	base := strings.ToLower(prog[strings.LastIndexAny(prog, `\/`)+1:])
	if base != "takt" && base != "takt.exe" {
		return ""
	}
	return strings.NewReplacer(`\"`, `"`, `\$`, "$", "\\`", "`").Replace(prog)
}

// AddHook registers Takt's hooks in the settings file at path, keeping
// everything else in it. changed is false when they are there already.
func AddHook(path, takt string) (changed bool, err error) {
	return editHooks(path, func(hooks map[string]any) (bool, error) {
		changed := false
		for _, th := range taktHooks {
			list, err := eventList(path, hooks, th.event)
			if err != nil {
				return false, err
			}
			list, c := addTaktHook(list, th, hookCommand(takt, th.args))
			if c {
				hooks[th.event] = list
				changed = true
			}
		}
		return changed, nil
	})
}

// addTaktHook puts cmd in list as th, once: it points an entry of th's at
// cmd when there is one (takt moved), else adds a group with it.
func addTaktHook(list []any, th taktHook, cmd string) ([]any, bool) {
	found, changed := false, false
	for _, g := range list {
		group, _ := g.(map[string]any)
		hooks, _ := group["hooks"].([]any)
		for _, h := range hooks {
			entry, _ := h.(map[string]any)
			if c, _ := entry["command"].(string); entry != nil && hookProgram(c, th.args) != "" {
				found = true
				if c != cmd {
					entry["command"] = cmd
					changed = true
				}
			}
		}
	}
	if found {
		return list, changed
	}
	group := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": cmd, "timeout": 10}}}
	if th.matcher != "" {
		group["matcher"] = th.matcher
	}
	return append(list, group), true
}

// RemoveHook takes Takt's hooks out of the settings file at path, and the
// groups and keys they leave empty; the person's hooks stay.
func RemoveHook(path string) (removed bool, err error) {
	return editHooks(path, func(hooks map[string]any) (bool, error) {
		removed := false
		for _, th := range taktHooks {
			list, ok := hooks[th.event].([]any)
			if !ok {
				continue
			}
			var kept []any
			for _, g := range list {
				group, ok := g.(map[string]any)
				entries, isList := group["hooks"].([]any)
				if !ok || !isList {
					kept = append(kept, g)
					continue
				}
				var keptEntries []any
				for _, h := range entries {
					entry, _ := h.(map[string]any)
					if c, _ := entry["command"].(string); entry != nil && hookProgram(c, th.args) != "" {
						removed = true
						continue
					}
					keptEntries = append(keptEntries, h)
				}
				if len(keptEntries) == 0 && len(entries) > 0 {
					continue
				}
				group["hooks"] = keptEntries
				kept = append(kept, group)
			}
			if len(kept) == 0 {
				delete(hooks, th.event)
			} else {
				hooks[th.event] = kept
			}
		}
		return removed, nil
	})
}

// eventList is the list of hook groups for event in hooks, or an error
// when it is something Takt can't read.
func eventList(path string, hooks map[string]any, event string) ([]any, error) {
	list, ok := hooks[event].([]any)
	if !ok && hooks[event] != nil {
		return nil, errors.New(path + ": hooks." + event + " isn't a list Takt can read; add the hook there yourself")
	}
	return list, nil
}

// readHooks reads the hooks object of a settings file (nil for a file
// that doesn't exist or has none).
func readHooks(path string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	doc := map[string]any{}
	if len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &doc); err != nil || doc == nil {
			return nil, errors.New(path + " isn't JSON Takt can read")
		}
	}
	hooks, ok := doc["hooks"].(map[string]any)
	if !ok && doc["hooks"] != nil {
		return nil, errors.New(path + ": hooks isn't an object Takt can read")
	}
	return hooks, nil
}

// taktHookPrograms is, for each of Takt's hooks in the settings file at
// path, the takt it runs (missing: not there).
func taktHookPrograms(path string) (map[taktHook]string, error) {
	hooks, err := readHooks(path)
	if err != nil {
		return nil, err
	}
	out := map[taktHook]string{}
	for _, th := range taktHooks {
		list, _ := hooks[th.event].([]any)
		for _, g := range list {
			group, _ := g.(map[string]any)
			entries, _ := group["hooks"].([]any)
			for _, h := range entries {
				entry, _ := h.(map[string]any)
				c, _ := entry["command"].(string)
				if p := hookProgram(c, th.args); p != "" && out[th] == "" {
					out[th] = p
				}
			}
		}
	}
	return out, nil
}

// editHooks changes the hooks object of a settings file, writing it only
// when change says so. A file that isn't JSON is left alone.
func editHooks(path string, change func(hooks map[string]any) (bool, error)) (bool, error) {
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
	changed, err := change(hooks)
	if err != nil || !changed {
		return false, err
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
