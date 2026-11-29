package coord

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/link"
)

func TestJoinTokensBindRejoinAndRevoke(t *testing.T) {
	ts := &tokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}
	first, _ := ts.mint()
	if name, err := ts.auth(first, link.Hello{Machine: "Mac-Mini.local"}); err != nil || name != "mac-mini" {
		t.Fatalf("first join: %q %v", name, err)
	}
	// Bound: the same token keeps its name whatever the worker says later.
	if name, _ := ts.auth(first, link.Hello{Machine: "other"}); name != "mac-mini" {
		t.Fatalf("token moved to %q", name)
	}
	if _, err := ts.auth("tkj_nope", link.Hello{Machine: "x"}); err == nil || !strings.Contains(err.Error(), "unknown token") {
		t.Fatalf("unknown token: %v", err)
	}
	// The wiped Mac joins again: the new token takes the name, the old one stops.
	second, _ := ts.mint()
	if name, err := ts.auth(second, link.Hello{Machine: "mac-mini"}); err != nil || name != "mac-mini" {
		t.Fatalf("rejoin: %q %v", name, err)
	}
	if _, err := ts.auth(first, link.Hello{Machine: "mac-mini"}); !errors.Is(err, link.ErrRevoked) {
		t.Fatalf("old token after rejoin: %v", err)
	}
	if !ts.revoke("mac-mini") {
		t.Fatal("nothing revoked")
	}
	if _, err := ts.auth(second, link.Hello{Machine: "mac-mini"}); !errors.Is(err, link.ErrRevoked) {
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
