package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

// logs with until waits for a line: past its timeout it answers that the
// job still waits or runs and to call again; for a job that ended without
// the line it says so with its state; a bad pattern is refused.
func TestLogsUntilTool(t *testing.T) {
	cs, c := agentSession(t)
	j, err := c.Submit(model.Job{Command: "true", WorkDir: t.TempDir(), RepoID: "stuck", SnapshotRef: "refs/takt/stuck", Kind: "stuck", Detached: true,
		Needs: model.Needs{Cores: 1, MemMB: 128, Features: []string{"browser"}}})
	if err != nil {
		t.Fatal(err)
	}
	text, isErr := callText(t, cs, "logs", map[string]any{"job_id": j.ID, "until": "Listening on", "timeout_seconds": 1})
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil || isErr {
		t.Fatalf("%v %v: %s", err, isErr, text)
	}
	if next, _ := out["next"].(string); out["matched"] != false || out["state"] != string(model.StateQueued) || !strings.Contains(next, "call logs with until again") {
		t.Fatalf("timed out: %s", text)
	}

	if err := c.Cancel(j.ID, "test"); err != nil {
		t.Fatal(err)
	}
	text, isErr = callText(t, cs, "logs", map[string]any{"job_id": j.ID, "until": "Listening on"})
	if isErr || !strings.Contains(text, `"matched": false`) || !strings.Contains(text, `"state": "cancelled"`) || !strings.Contains(text, "ended before a line matched") {
		t.Fatalf("ended: %v %s", isErr, text)
	}

	if text, isErr := callText(t, cs, "logs", map[string]any{"job_id": j.ID, "until": "("}); !isErr || !strings.Contains(text, "isn't a regular expression") {
		t.Fatalf("bad pattern: %v %s", isErr, text)
	}
}
