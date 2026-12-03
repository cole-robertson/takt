package hook

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sessionEvent(cwd string) string {
	b, _ := json.Marshal(map[string]string{"hook_event_name": "SessionStart", "source": "startup", "cwd": cwd})
	return string(b)
}

func repo(t *testing.T, name string, files ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		p := filepath.Join(dir, f)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The session hook protects the session and tells the agent, in two
// lines, whether the fleet is ready and whether the project has an image.
func TestSessionStartContext(t *testing.T) {
	protected := func() (bool, bool, string) { return true, true, "" }
	fleet := func() (Fleet, error) { return Fleet{Ready: 3, Asleep: 1, Total: 4}, nil }
	calls := 0
	s := Session{Protect: func() (bool, bool, string) { calls++; return protected() }, Fleet: fleet}

	var out bytes.Buffer
	SessionStart(strings.NewReader(sessionEvent(repo(t, "webapp", "Dockerfile"))), &out, func(string) string { return "" }, s)
	var got output
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	want := "Takt: this session is protected: when memory runs short, Takt's jobs stop before it. 3 of the fleet's 4 machines are ready for jobs, and 1 asleep that Takt wakes when work needs them.\n" +
		"Takt: webapp has an image (Dockerfile), so its jobs run on any machine that fits."
	if got.HookSpecificOutput.HookEventName != "SessionStart" || got.HookSpecificOutput.AdditionalContext != want {
		t.Fatalf("got %+v\nwant %q", got.HookSpecificOutput, want)
	}
	if calls != 1 {
		t.Errorf("protected %d times", calls)
	}

	// No image: the agent creates one before running jobs.
	ctx := SessionContext(s, repo(t, "api"))
	if !strings.Contains(ctx, "Takt: api has no image: create .devcontainer/ before running jobs") {
		t.Fatalf("no image: %q", ctx)
	}
	// Outside a repository: one line.
	if ctx := SessionContext(s, t.TempDir()); strings.Contains(ctx, "\n") || !strings.HasPrefix(ctx, "Takt: this session is protected") {
		t.Fatalf("outside a repository: %q", ctx)
	}
}

func TestSessionStartFleetAndProtection(t *testing.T) {
	for _, c := range []struct {
		name    string
		protect func() (bool, bool, string)
		fleet   func() (Fleet, error)
		want    string
	}{
		{"no protection on this OS", func() (bool, bool, string) { return false, false, "" },
			func() (Fleet, error) { return Fleet{Ready: 1, Total: 1}, nil },
			"Takt: the fleet's one machine is ready for jobs."},
		{"protection failed", func() (bool, bool, string) { return false, true, "busctl not found" },
			func() (Fleet, error) { return Fleet{Ready: 2, Total: 2}, nil },
			"Takt: this session isn't protected (busctl not found); run takt protect --self. 2 of the fleet's 2 machines are ready for jobs."},
		{"coordinator down", func() (bool, bool, string) { return true, true, "" },
			func() (Fleet, error) { return Fleet{}, errors.New("dial unix: no such file") },
			"Takt: this session is protected: when memory runs short, Takt's jobs stop before it. The coordinator isn't answering, so jobs wait until it is back; takt status says why."},
		{"all asleep", func() (bool, bool, string) { return false, false, "" },
			func() (Fleet, error) { return Fleet{Asleep: 2, Total: 2}, nil },
			"Takt: the fleet's 2 machines are asleep; Takt wakes one when a job needs it."},
		{"some asleep, none ready", func() (bool, bool, string) { return false, false, "" },
			func() (Fleet, error) { return Fleet{Asleep: 1, Total: 3}, nil },
			"Takt: none of the fleet's 3 machines is ready; Takt wakes one of the 1 asleep when a job needs it."},
		{"none ready", func() (bool, bool, string) { return false, false, "" },
			func() (Fleet, error) { return Fleet{Total: 3}, nil },
			"Takt: none of the fleet's 3 machines is ready, so jobs wait; takt status says why."},
		{"one machine, asleep", func() (bool, bool, string) { return false, false, "" },
			func() (Fleet, error) { return Fleet{Asleep: 1, Total: 1}, nil },
			"Takt: the fleet's one machine is asleep; Takt wakes it when a job needs it."},
	} {
		if got := SessionContext(Session{Protect: c.protect, Fleet: c.fleet}, ""); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// Inside a Takt job, a session is the job's own work: the hook does
// nothing, and protects nothing.
func TestSessionStartInsideAJob(t *testing.T) {
	called := false
	s := Session{Protect: func() (bool, bool, string) { called = true; return true, true, "" }}
	var out bytes.Buffer
	SessionStart(strings.NewReader(sessionEvent("")), &out, func(k string) string {
		if k == "TAKT_JOB_ID" {
			return "j1"
		}
		return ""
	}, s)
	if out.Len() != 0 || called {
		t.Fatalf("inside a job: %q, protected %v", out.String(), called)
	}
}
