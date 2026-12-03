package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// codexHome is a home with Codex installed (its folder) and a hooks.json
// holding a hook of the person's own, then Takt's.
func codexHome(t *testing.T) (home, hooksPath, configPath string) {
	t.Helper()
	home, _ = agentsHome(t)
	dir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hooksPath = filepath.Join(dir, "hooks.json")
	mine := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"my-guard"}]}]}}`
	if err := os.WriteFile(hooksPath, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	return home, hooksPath, filepath.Join(dir, "config.toml")
}

// Codex keeps trust as hooks.state."<hooks.json>:pre_tool_use:<group>:<handler>";
// Takt's hook is the second group here, so only that key counts.
func TestCodexHookTrust(t *testing.T) {
	home, hooksPath, configPath := codexHome(t)
	if got := codexHookTrust(home); got != CodexNoHook {
		t.Fatalf("before Takt's hook: %v", got)
	}
	if _, err := AddHook(hooksPath, "/usr/bin/takt"); err != nil {
		t.Fatal(err)
	}
	if got := codexHookTrust(home); got != CodexUntrusted {
		t.Fatalf("no config.toml: %v", got)
	}
	state := func(key, body string) string {
		return "[hooks.state.\"" + key + "\"]\n" + body + "\n"
	}
	// Takt's session hook is the first SessionStart group: the person has
	// none.
	session := state(hooksPath+":session_start:0:0", `trusted_hash = "sha256:cc"`)
	for _, c := range []struct {
		name, config string
		want         CodexTrust
	}{
		{"the person's hook trusted, not Takt's",
			"model = \"x\"\n" + state(hooksPath+":pre_tool_use:0:0", `trusted_hash = "sha256:aa"`), CodexUntrusted},
		{"Takt's hooks trusted",
			"# mine\n" + state(hooksPath+":pre_tool_use:1:0", `trusted_hash = "sha256:bb"`) + session, CodexTrusted},
		{"only Takt's pre-tool hook trusted",
			state(hooksPath+":pre_tool_use:1:0", `trusted_hash = "sha256:bb"`), CodexUntrusted},
		{"the same index in another hooks.json",
			state("/elsewhere/.codex/hooks.json:pre_tool_use:1:0", `trusted_hash = "sha256:bb"`) + session, CodexUntrusted},
		{"Takt's hook turned off",
			state(hooksPath+":pre_tool_use:1:0", "enabled = false\ntrusted_hash = \"sha256:bb\"") + session, CodexDisabled},
		{"a config.toml Takt can't read", "this isn't toml [", CodexTrustUnknown},
	} {
		if err := os.WriteFile(configPath, []byte(c.config), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := codexHookTrust(home); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// The installer says how to trust Takt's hook while Codex won't run it,
// and says nothing once Codex trusts the hook as it is.
func TestInstallHooksTellsHowToTrustInCodex(t *testing.T) {
	home, hooksPath, configPath := codexHome(t)
	written, notes := InstallHooks(home, fakeTakt(t, home), []string{"codex"})
	if len(written) != 1 || written[0] != hooksPath {
		t.Fatalf("written %v", written)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "only once you trust them") || !strings.Contains(notes[0], "/hooks") {
		t.Fatalf("notes %q", notes)
	}
	if b, err := os.ReadFile(configPath); err == nil {
		t.Fatalf("Takt wrote Codex's config.toml: %s", b)
	}
	if lines, ok := HookCheck(home); ok || len(lines) != 1 || !strings.Contains(lines[0], "hasn't trusted them") {
		t.Fatalf("check: %v %q", ok, lines)
	}

	trusted := "[hooks.state.\"" + hooksPath + ":pre_tool_use:1:0\"]\ntrusted_hash = \"sha256:bb\"\n" +
		"[hooks.state.\"" + hooksPath + ":session_start:0:0\"]\ntrusted_hash = \"sha256:cc\"\n"
	if err := os.WriteFile(configPath, []byte(trusted), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, notes := InstallHooks(home, fakeTakt(t, home), []string{"codex"}); len(notes) != 0 {
		t.Fatalf("trusted and unchanged, yet: %q", notes)
	}
	if lines, ok := HookCheck(home); !ok || len(lines) != 1 || !strings.Contains(lines[0], "Codex trusts them") {
		t.Fatalf("check: %v %q", ok, lines)
	}
	// Takt moved: the hook's command changed, so Codex asks again.
	if _, notes := InstallHooks(home, "/opt/takt/takt", []string{"codex"}); len(notes) != 1 || !strings.Contains(notes[0], "trust") {
		t.Fatalf("moved, yet: %q", notes)
	}
	if b, _ := os.ReadFile(configPath); string(b) != trusted {
		t.Fatalf("config.toml changed: %s", b)
	}
}

func TestHookCheckWithoutTheHook(t *testing.T) {
	home, _, _ := codexHome(t)
	if lines, ok := HookCheck(home); ok || len(lines) != 1 || !strings.Contains(lines[0], "takt skill install --agents codex") {
		t.Fatalf("check: %v %q", ok, lines)
	}
}
