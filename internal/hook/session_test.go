package hook

import (
	"encoding/json"
	"strings"
	"testing"
)

// The hook's tests never read the session they run in.
func init() { sessionWarning = func() string { return "" } }

// A session stalled at its own memory cap: nothing said so, and the agent
// went on starting work in it. The hook says it beside a command that
// runs, and in a deny's reason.
func TestPreToolWarnsASessionAtItsCap(t *testing.T) {
	const warning = "Takt: this session is at its memory cap (12.5G of 12G, 98% stalled)."
	old := sessionWarning
	sessionWarning = func() string { return warning }
	t.Cleanup(func() { sessionWarning = old })

	var res map[string]map[string]any
	out := runHook(t, event("git status", t.TempDir()), nil)
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	h := res["hookSpecificOutput"]
	if h["hookEventName"] != "PreToolUse" || h["additionalContext"] != warning {
		t.Errorf("light command: %s", out)
	}
	// No decision: the command goes on through the usual permission flow.
	if _, ok := h["permissionDecision"]; ok {
		t.Errorf("a decision with the warning: %s", out)
	}
	out = runHook(t, event("cargo test", t.TempDir()), nil)
	if !strings.Contains(out, `"deny"`) || !strings.Contains(out, "takt run") || !strings.Contains(out, "at its memory cap") || strings.Contains(out, "additionalContext") {
		t.Errorf("heavy command: %s", out)
	}
	// Inside a Takt job, nothing.
	if out := runHook(t, event("git status", ""), map[string]string{"TAKT_JOB_ID": "j"}); out != "" {
		t.Errorf("in a job: %s", out)
	}
}

// Below its cap, a command that runs gets no output at all, as before.
func TestPreToolSaysNothingBelowTheCap(t *testing.T) {
	if out := runHook(t, event("git status", t.TempDir()), nil); out != "" {
		t.Errorf("%q", out)
	}
}
