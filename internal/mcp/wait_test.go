package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"takt.now/takt/internal/model"
)

// wait answers within its timeout with the job still running (here
// queued: only a stopped machine has what it needs), says to call wait
// again, and sends progress notifications meanwhile to a caller that asked
// for them.
func TestWaitTimesOutWithProgress(t *testing.T) {
	old := progressEvery
	progressEvery = 50 * time.Millisecond
	t.Cleanup(func() { progressEvery = old })

	var progress atomic.Int32
	var lastMsg atomic.Value
	cs, c := agentSessionWith(t, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			progress.Add(1)
			lastMsg.Store(req.Params.Message)
		},
	})
	j, err := c.Submit(model.Job{Command: "true", WorkDir: t.TempDir(), RepoID: "stuck", SnapshotRef: "refs/takt/stuck", Kind: "stuck", Detached: true,
		Needs: model.Needs{Cores: 1, MemMB: 128, Features: []string{"browser"}}})
	if err != nil {
		t.Fatal(err)
	}
	params := &mcp.CallToolParams{Name: "wait", Arguments: map[string]any{"job_id": j.ID, "timeout_seconds": 1}}
	params.SetProgressToken("tok")
	start := time.Now()
	res, err := cs.CallTool(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("wait took %s with a 1 s timeout", took)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	next, _ := out["next"].(string)
	prog, _ := out["progress"].(string)
	if res.IsError || out["state"] != string(model.StateQueued) || !strings.Contains(next, "call wait again") || !strings.Contains(prog, j.ID) {
		t.Fatalf("still waiting: %s", text)
	}
	if progress.Load() == 0 {
		t.Fatal("no progress notification while waiting")
	}
	if msg, _ := lastMsg.Load().(string); !strings.Contains(msg, j.ID) {
		t.Errorf("progress message: %q", msg)
	}

	// A job that ended answers its result, without the whole job record.
	if err := c.Cancel(j.ID, "test"); err != nil {
		t.Fatal(err)
	}
	text, isErr := callText(t, cs, "wait", map[string]any{"job_id": j.ID})
	if isErr || !strings.Contains(text, `"state": "cancelled"`) || !strings.Contains(text, `"job_id": "`+j.ID) || strings.Contains(text, `"command"`) {
		t.Errorf("ended: %v %s", isErr, text)
	}

	// Without a job_id and with no job of its own, wait says so.
	if text, isErr := callText(t, cs, "wait", map[string]any{}); !isErr || !strings.Contains(text, "no job_id given") || !strings.Contains(text, `{"job_id": "<id>"}`) {
		t.Errorf("no job_id: %q %v", text, isErr)
	}

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "run" && !strings.Contains(tool.Description, "nothing tells you when it finishes, so call wait") {
			t.Errorf("run says how to get the result: %s", tool.Description)
		}
	}
}

// wait without a job_id (a client that deferred its schema sends {})
// waits for the caller's newest job, and says which it picked.
func TestWaitWithoutJobIDWaitsForTheNewest(t *testing.T) {
	cs, c := agentSession(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	submit := func(kind string) model.Job {
		j, err := c.Submit(model.Job{Command: "true", WorkDir: dir, RepoID: "stuck", SnapshotRef: "refs/takt/stuck", Kind: kind, Detached: true,
			Needs: model.Needs{Cores: 1, MemMB: 128, Features: []string{"browser"}}})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	submit("older")
	time.Sleep(10 * time.Millisecond)
	newest := submit("newest")
	text, isErr := callText(t, cs, "wait", map[string]any{"timeout_seconds": 1})
	if isErr || !strings.Contains(text, `"job_id": "`+newest.ID) || !strings.Contains(text, "no job_id given, so this waited for your newest job, "+newest.ID) {
		t.Errorf("wait {}: %v %s", isErr, text)
	}
}

// A session's own run comes before anything status lists.
func TestSessionNewestRun(t *testing.T) {
	var s session
	if s.newestRun() != "" {
		t.Fatal("a new session ran nothing")
	}
	s.ran("a")
	s.ran("b")
	if got := s.newestRun(); got != "b" {
		t.Errorf("newest run: %q", got)
	}
}
