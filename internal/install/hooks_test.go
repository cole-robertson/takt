package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The person's settings, with hooks of their own, a PreToolUse on Bash
// among them.
const theirSettings = `{
  "model": "opus",
  "hooks": {
    "SessionStart": [{"hooks": [{"type": "command", "command": "herdr session && echo ok > /dev/null"}]}],
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "my-guard"}]}]
  }
}`

func preToolCommands(t *testing.T, path string) []string {
	t.Helper()
	return hookCommands(t, path, "PreToolUse")
}

func sessionCommands(t *testing.T, path string) []string {
	t.Helper()
	return hookCommands(t, path, "SessionStart")
}

func hookCommands(t *testing.T, path, event string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	var out []string
	for _, g := range doc.Hooks[event] {
		for _, h := range g.Hooks {
			out = append(out, g.Matcher+": "+h.Command)
		}
	}
	return out
}

func TestAddHookMergesOnceAndRemoves(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, []byte(theirSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := AddHook(p, "/usr/bin/takt"); err != nil || !changed {
		t.Fatalf("add: %v %v", changed, err)
	}
	got := preToolCommands(t, p)
	if len(got) != 2 || got[0] != "Bash: my-guard" || got[1] != "Bash: /usr/bin/takt hook pre-tool" {
		t.Fatalf("after add: %q", got)
	}
	// The session hook goes beside the person's own, with no matcher: it
	// runs for every session, new or resumed.
	if got := sessionCommands(t, p); len(got) != 2 || got[1] != ": /usr/bin/takt hook session-start" {
		t.Fatalf("session hooks after add: %q", got)
	}
	first, _ := os.ReadFile(p)
	if !strings.Contains(string(first), `"model": "opus"`) || !strings.Contains(string(first), "herdr session && echo ok > /dev/null") {
		t.Fatalf("lost or mangled the person's settings:\n%s", first)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}

	// Again: nothing changes.
	if changed, err := AddHook(p, "/usr/bin/takt"); err != nil || changed {
		t.Fatalf("second add: %v %v", changed, err)
	}
	if again, _ := os.ReadFile(p); string(again) != string(first) {
		t.Fatalf("second add rewrote the file")
	}
	// Takt moved: the one entry follows it.
	if changed, _ := AddHook(p, "/opt/my tools/takt"); !changed {
		t.Fatal("a moved takt didn't update the hook")
	}
	if got := preToolCommands(t, p); len(got) != 2 || got[1] != `Bash: "/opt/my tools/takt" hook pre-tool` {
		t.Fatalf("after move: %q", got)
	}
	if got := sessionCommands(t, p); len(got) != 2 || got[1] != `: "/opt/my tools/takt" hook session-start` {
		t.Fatalf("session hooks after move: %q", got)
	}
	if progs, err := taktHookPrograms(p); err != nil || progs[preToolHook] != "/opt/my tools/takt" || progs[sessionStartHook] != "/opt/my tools/takt" {
		t.Fatalf("programs %v %v", progs, err)
	}

	if removed, err := RemoveHook(p); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if got := preToolCommands(t, p); len(got) != 1 || got[0] != "Bash: my-guard" {
		t.Fatalf("after remove: %q", got)
	}
	if got := sessionCommands(t, p); len(got) != 1 || got[0] != ": herdr session && echo ok > /dev/null" {
		t.Fatalf("session hooks after remove: %q", got)
	}
	if removed, _ := RemoveHook(p); removed {
		t.Error("removed twice")
	}
}

// A file with only Takt's hook ends up with no hooks key at all; a file
// Takt can't read is left as it is.
func TestAddHookFreshAndUnreadable(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "new", "settings.json")
	if _, err := AddHook(p, "takt"); err != nil {
		t.Fatal(err)
	}
	if got := preToolCommands(t, p); len(got) != 1 || got[0] != "Bash: takt hook pre-tool" {
		t.Fatalf("fresh: %q", got)
	}
	if _, err := RemoveHook(p); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); strings.TrimSpace(string(b)) != "{}" {
		t.Errorf("left %s", b)
	}

	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte("{ // comments\n}"), 0o644)
	if _, err := AddHook(bad, "takt"); err == nil {
		t.Error("wrote into a file it can't read")
	}
	if b, _ := os.ReadFile(bad); string(b) != "{ // comments\n}" {
		t.Errorf("changed it: %s", b)
	}
}

func TestIsTaktHook(t *testing.T) {
	for cmd, want := range map[string]bool{
		"takt hook pre-tool":                             true,
		"/usr/bin/takt hook pre-tool":                    true,
		`"C:\Program Files\takt\takt.exe" hook pre-tool`: true,
		"my-guard":               false,
		"other hook pre-tool":    false,
		"takt hook pre-tool --x": false,
	} {
		if got := isTaktHook(cmd); got != want {
			t.Errorf("%q: %v", cmd, got)
		}
	}
}

// takt skill install adds the hook only for agents installed here, and
// takt uninstall takes it back.
func TestInstallHooksAndRemoveAgents(t *testing.T) {
	home, _ := agentsHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	_ = os.WriteFile(settings, []byte(theirSettings), 0o644)
	written, notes := InstallHooks(home, "/usr/bin/takt", ChosenAgents([]string{"all"}))
	if len(notes) != 0 || len(written) != 1 || written[0] != settings {
		t.Fatalf("written %v notes %v", written, notes)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); err == nil {
		t.Error("made a .codex for an agent that isn't here")
	}
	if written, _ := InstallHooks(home, "/usr/bin/takt", []string{"cursor"}); len(written) != 0 {
		t.Errorf("cursor has no hooks: %v", written)
	}
	RemoveAgents(home)
	if got := preToolCommands(t, settings); len(got) != 1 || got[0] != "Bash: my-guard" {
		t.Fatalf("after uninstall: %q", got)
	}
}
