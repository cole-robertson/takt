package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
)

// run answers what the CLI prints, never the job record (its repository,
// snapshot, image and environment): for a job still waiting, where it is
// and to call wait; for one that ended, its result as wait gives it.
func TestRunAnswersWhatTheCLIPrints(t *testing.T) {
	stateDir, err := os.MkdirTemp("", "takt-mcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(stateDir) })
	c, err := coord.New(coord.Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := c.AddMachine(model.Machine{Name: "laptop", OS: "linux", Arch: "amd64", Online: true, PausedSince: time.Now(), Cores: 16, MemTotalMB: 32768,
		Docker: &model.DockerEngine{}, Features: []string{"linux", "amd64", "docker", "browser"}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = c.ServeUnix(ctx) }()
	time.Sleep(100 * time.Millisecond)
	client := coord.NewClient(stateDir)

	j, err := c.Submit(model.Job{Command: "true", WorkDir: t.TempDir(), RepoID: "stuck", SnapshotRef: "refs/takt/stuck", Kind: "stuck", Detached: true,
		Env: []string{"SECRETISH=1"}, Needs: model.Needs{Cores: 1, MemMB: 128, Features: []string{"browser"}}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, out map[string]any, want ...string) {
		t.Helper()
		b, _ := json.Marshal(out)
		text := string(b)
		for _, internal := range []string{"repo_id", "snapshot_ref", "SECRETISH", `"command"`, `"needs"`} {
			if strings.Contains(text, internal) {
				t.Errorf("%s answers %s: %s", what, internal, text)
			}
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s lacks %s: %s", what, w, text)
			}
		}
		if len(text) > 1500 {
			t.Errorf("%s is %d bytes: %s", what, len(text), text)
		}
	}
	check("a queued job", pendingAnswer(ctx, client, j), `"job_id":"`+j.ID, `"state":"queued"`, "call wait with this job_id", `"progress":"`+j.ID)

	if err := c.Cancel(j.ID, "test"); err != nil {
		t.Fatal(err)
	}
	ended, err := client.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("an ended job", finishedAnswer(ctx, client, ended), `"job_id":"`+j.ID, `"state":"cancelled"`, `"exit_code"`)
}
