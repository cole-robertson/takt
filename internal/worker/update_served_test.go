//go:build !windows

package worker

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A coordinator that names its own version but serves a build of another
// (one a deploy left behind) must not have the worker switch to it: the
// worker would find itself on the other version and update again each
// time it starts.
func TestAServedBuildOfAnotherVersionIsRefused(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "takt")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho running\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	serve := func(version string) func(string) (*http.Response, error) {
		return func(string) (*http.Response, error) {
			h := http.Header{}
			h.Set("X-Takt-Version", "1.2.3")
			body := "#!/bin/sh\n[ \"$1\" = version ] && echo " + version + "\n"
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	if replaceSelf(context.Background(), serve("1.2.3+abcdef0"), exe, "1.2.3", false) {
		t.Fatal("switched to a build of another version")
	}
	if b, _ := os.ReadFile(exe); !strings.Contains(string(b), "running") {
		t.Fatalf("the running build was replaced: %s", b)
	}
	if _, err := os.Stat(exe + ".new"); err == nil {
		t.Fatal("the refused build was left beside it")
	}
	if !replaceSelf(context.Background(), serve("1.2.3"), exe, "1.2.3", false) {
		t.Fatal("refused the right build")
	}
	if got := buildVersion(exe); got != "1.2.3" {
		t.Fatalf("now runs %q", got)
	}
}
