package mcpserver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
)

// A server notices an update installing a new takt where it started from,
// however the install puts it there, and keeps its own build otherwise.
func TestBuildReplaced(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "takt")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	started := func() *build {
		t.Helper()
		info, err := os.Stat(exe)
		if err != nil {
			t.Fatal(err)
		}
		return &build{path: exe, info: info}
	}

	write(exe, "old build")
	b := started()
	if path, ok := b.replaced(); ok {
		t.Errorf("the same file is the same build: %s", path)
	}

	// An install that renames a new file into place.
	write(exe+".new", "new build")
	if err := os.Rename(exe+".new", exe); err != nil {
		t.Fatal(err)
	}
	if path, ok := b.replaced(); !ok || path != exe {
		t.Errorf("renamed into place: %q %v", path, ok)
	}

	// An install that writes over the file: same size, a later mtime.
	b = started()
	write(exe, "NEW BUILD")
	later := b.info.ModTime().Add(time.Second)
	if err := os.Chtimes(exe, later, later); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.replaced(); !ok {
		t.Error("written over in place")
	}

	// Nothing installed there any more: the server's own build stays.
	b = started()
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.replaced(); ok {
		t.Error("a removed takt can't take a submit")
	}
	if _, ok := (*build)(nil).replaced(); ok {
		t.Error("a server with no executable to watch keeps its build")
	}
}

// A submit handed to the installed takt comes back with its job and notes;
// one that build can't take at all falls back to the server's own.
func TestSubmitThroughInstalledTakt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts stand in for the installed takt")
	}
	dir := t.TempDir()
	script := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ctx := context.Background()

	ok := script("new", `cat >/dev/null; echo '{"job":{"id":"j1"},"notes":["takt.yml: ignoring colour (not a key Takt reads)"]}'`)
	j, notes, err := submitThrough(ctx, ok, SubmitInput{Command: "true"}, "test-agent")
	if err != nil || j.ID != "j1" || len(notes) != 1 || !strings.Contains(notes[0], "ignoring colour") {
		t.Errorf("installed takt: %+v %v %v", j, notes, err)
	}

	failed := script("failed", `cat >/dev/null; echo '{"error":"no machine can run a job that needs sparc","notes":["a note"]}'`)
	if _, notes, err := submitThrough(ctx, failed, SubmitInput{Command: "true"}, ""); err == nil || errors.Is(err, errNoInstalledSubmit) || len(notes) != 1 {
		t.Errorf("a submit the installed takt refused is refused: %v %v", notes, err)
	}

	old := script("old", `echo usage; echo 'takt: unknown command "mcp-submit"' >&2; exit 2`)
	if _, _, err := submitThrough(ctx, old, SubmitInput{Command: "true"}, ""); !errors.Is(err, errNoInstalledSubmit) {
		t.Errorf("a build without mcp-submit: %v", err)
	}
	if _, _, err := submitThrough(ctx, filepath.Join(dir, "missing"), SubmitInput{Command: "true"}, ""); !errors.Is(err, errNoInstalledSubmit) {
		t.Errorf("no takt to run: %v", err)
	}

	crashed := script("crashed", `echo 'panic: boom' >&2; exit 2`)
	if _, _, err := submitThrough(ctx, crashed, SubmitInput{Command: "true"}, ""); err == nil || errors.Is(err, errNoInstalledSubmit) || !strings.Contains(err.Error(), "panic: boom") {
		t.Errorf("a takt that failed partway mustn't submit twice: %v", err)
	}
}

// The takt.yml keys a build ignores, and what ShipProject tells the
// submitter, reach the agent in the tool result, once each.
func TestSubmitNotesInToolResult(t *testing.T) {
	cs, _ := agentSession(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	yml := "colour: red\njobs:\n  test: { run: go test ./..., runs-on: [sparc] }\n"
	if err := os.WriteFile(filepath.Join(dir, "takt.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	text, isErr := callText(t, cs, "run", map[string]any{"job": "test", "work_dir": dir, "features": []string{"sparc"}})
	// No image, so it runs --here, and this test's machine runs no worker.
	if !isErr || !strings.Contains(text, "run takt setup") {
		t.Errorf("refused: %q", text)
	}
	if n := strings.Count(text, "takt.yml: ignoring colour (not a key Takt reads)"); n != 1 {
		t.Errorf("the ignored key, once (%d): %q", n, text)
	}
	if !strings.Contains(text, "has no image") || !strings.Contains(text, ".devcontainer/devcontainer.json") {
		t.Errorf("ShipProject's note: %q", text)
	}
}

// Every tool result says when the coordinator runs another takt.
func TestVersionMismatchInToolResult(t *testing.T) {
	dir, err := os.MkdirTemp("", "tkv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", coord.SocketPath(dir))
	if err != nil {
		t.Skip("no unix socket here:", err)
	}
	var version atomic.Value
	version.Store("9.9.9")
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Takt-Version", version.Load().(string))
		_, _ = w.Write([]byte("{}"))
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })

	client := coord.NewClient(dir)
	if note := versionNote(client); note != "" {
		t.Errorf("nothing asked yet: %q", note)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ct, st := mcp.NewInMemoryTransports()
	if _, err := newServer(client, nil).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })

	text, _ := callText(t, cs, "status", nil)
	want := "Version mismatch: the coordinator runs takt 9.9.9 and this takt mcp server runs " + model.BuildVersion
	if !strings.Contains(text, want) {
		t.Errorf("status: %q lacks %q", text, want)
	}
	// Once per connection: the next answers during the deploy don't repeat it.
	for range 2 {
		if text, _ := callText(t, cs, "status", nil); strings.Contains(text, "mismatch") {
			t.Errorf("said again: %q", text)
		}
	}
	// Another version is news.
	version.Store("9.9.10")
	if text, _ := callText(t, cs, "status", nil); !strings.Contains(text, "runs takt 9.9.10") {
		t.Errorf("a new version wasn't said: %q", text)
	}
	version.Store(model.BuildVersion)
	if text, _ := callText(t, cs, "status", nil); strings.Contains(text, "mismatch") {
		t.Errorf("same versions: %q", text)
	}
}
