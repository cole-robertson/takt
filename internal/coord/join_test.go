package coord

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/worker"
)

func TestJoinTokensBindRejoinAndRevoke(t *testing.T) {
	ts := &tokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}
	first, _ := ts.mint()
	if name, err := ts.auth(first, link.Hello{Machine: "Build-Mac.local"}); err != nil || name != "build-mac" {
		t.Fatalf("first join: %q %v", name, err)
	}
	// Bound: the same token keeps its name whatever the worker says later.
	if name, _ := ts.auth(first, link.Hello{Machine: "other"}); name != "build-mac" {
		t.Fatalf("token moved to %q", name)
	}
	if _, err := ts.auth("tkj_nope", link.Hello{Machine: "x"}); err == nil || !strings.Contains(err.Error(), "unknown token") {
		t.Fatalf("unknown token: %v", err)
	}
	// The wiped Mac joins again: the new token takes the name, the old one stops.
	second, _ := ts.mint()
	if name, err := ts.auth(second, link.Hello{Machine: "build-mac"}); err != nil || name != "build-mac" {
		t.Fatalf("rejoin: %q %v", name, err)
	}
	if _, err := ts.auth(first, link.Hello{Machine: "build-mac"}); !errors.Is(err, link.ErrRevoked) {
		t.Fatalf("old token after rejoin: %v", err)
	}
	if !ts.revoke("build-mac") {
		t.Fatal("nothing revoked")
	}
	if _, err := ts.auth(second, link.Hello{Machine: "build-mac"}); !errors.Is(err, link.ErrRevoked) {
		t.Fatalf("after takt remove: %v", err)
	}
	if _, err := ts.auth(func() string { s, _ := ts.mint(); return s }(), link.Hello{Machine: "local"}); err == nil {
		t.Fatal("a worker took the name local")
	}
}

func TestUnusedJoinTokensExpireAndFailedSetupsForgetTheirs(t *testing.T) {
	ts := &tokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}
	tok, _ := ts.mint()
	ts.forget(tok)
	if _, err := ts.auth(tok, link.Hello{Machine: "vm"}); err == nil {
		t.Fatal("a forgotten token still joined")
	}
	old, _ := ts.mint()
	toks := ts.load()
	toks[len(toks)-1].Created = time.Now().Add(-2 * UnusedTokenTTL)
	_ = ts.save(toks)
	if _, err := ts.auth(old, link.Hello{Machine: "vm"}); err == nil {
		t.Fatal("an expired unused token still joined")
	}
}

func TestOnlyAJoinedTokenCanSayGoodbye(t *testing.T) {
	ts := &tokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}
	unused, _ := ts.mint()
	if ts.machineFor(unused) != "" {
		t.Fatal("an unused token named a machine")
	}
	joined, _ := ts.mint()
	_, _ = ts.auth(joined, link.Hello{Machine: "build-mac"})
	if ts.machineFor(joined) != "build-mac" {
		t.Fatal("a joined token didn't name its machine")
	}
	if _, err := ts.auth(unused, link.Hello{Machine: "x"}); err != nil {
		t.Fatalf("machineFor bound the unused token: %v", err)
	}
}

func TestCanaryBuildsAreServedWithTheirVersion(t *testing.T) {
	setHome(t, t.TempDir())
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/bin/canary/takt-linux-amd64", nil)
	req.SetPathValue("file", "takt-linux-amd64")
	c.serveCanaryBinary(rec, req)
	if rec.Code != 404 {
		t.Fatalf("served a canary with nothing staged: %d", rec.Code)
	}
	dir := worker.CanaryStagingDir()
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "VERSION"), []byte("0.1.0+abc1234\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "takt-linux-amd64"), []byte("bin"), 0o755)
	rec = httptest.NewRecorder()
	c.serveCanaryBinary(rec, req)
	if rec.Code != 200 || rec.Header().Get("X-Takt-Canary-Version") != "0.1.0+abc1234" || rec.Body.String() != "bin" {
		t.Fatalf("got %d %q %q", rec.Code, rec.Header().Get("X-Takt-Canary-Version"), rec.Body.String())
	}
}

func TestAFreshCoordinatorServesItsOwnBinaryToMachinesLikeIt(t *testing.T) {
	setHome(t, t.TempDir())
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	get := func(file string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/bin/"+file, nil)
		req.SetPathValue("file", file)
		c.serveBinary(rec, req)
		return rec
	}
	own := "takt-" + runtime.GOOS + "-" + runtime.GOARCH + exeSuffix()
	self, _ := os.Executable()
	want, _ := os.ReadFile(self)
	if rec := get(own); rec.Code != 200 || rec.Body.Len() != len(want) {
		t.Fatalf("nothing in BinDir: own binary got %d, %d bytes, want %d", rec.Code, rec.Body.Len(), len(want))
	}
	other := "takt-linux-arm64"
	if own == other {
		other = "takt-linux-amd64"
	}
	if rec := get(other); rec.Code != 404 || !strings.Contains(rec.Body.String(), BinDir()) {
		t.Fatalf("another platform with nothing in BinDir: %d %q", rec.Code, rec.Body.String())
	}
	_ = os.MkdirAll(BinDir(), 0o755)
	_ = os.WriteFile(filepath.Join(BinDir(), own), []byte("published"), 0o755)
	if rec := get(own); rec.Body.String() != "published" {
		t.Fatalf("a published build lost to the coordinator's own: %q", rec.Body.String()[:min(20, rec.Body.Len())])
	}
}
