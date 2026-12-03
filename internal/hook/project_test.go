package hook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cd ~/Code/takt && go test from a Chat with Work session was suggested
// as "chatwithwork: go test". The job is the project the line cd'd into,
// and that project's takt.yml local: decides what stays in the session.
func TestTheProjectIsWhereTheLineCdInto(t *testing.T) {
	root := t.TempDir()
	session := filepath.Join(root, "chatwithwork")
	other := filepath.Join(root, "takt")
	for _, d := range []string{session, other} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(other, "takt.yml"), []byte("local: go vet\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session, "takt.yml"), []byte("local: go test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := runHook(t, event("cd "+other+" && go test ./...", session), nil)
	if !strings.Contains(out, `takt run --name \"takt: go test\" --cwd `+other+` -- go test ./...`) {
		t.Fatalf("named after the session: %s", out)
	}
	// Without a cd, the session's project and its local: as before.
	if out := runHook(t, event("go test ./...", session), nil); out != "" {
		t.Fatalf("the session's local: %s", out)
	}
	// A cd out of any repository keeps the session's name.
	plain := filepath.Join(root, "scratch")
	_ = os.MkdirAll(plain, 0o755)
	if out := runHook(t, event("cd "+plain+" && cargo test", session), nil); !strings.Contains(out, `chatwithwork: cargo test`) {
		t.Fatalf("outside a repository: %s", out)
	}
}
