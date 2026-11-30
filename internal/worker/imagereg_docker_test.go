//go:build !windows

package worker

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/registry"
)

// TestRealDockerPushesAndPullsThroughTheProxy builds a tiny image, pushes it
// through the loopback proxy to a registry served over pinned TLS, removes
// it, and gets it back by pulling instead of building.
func TestRealDockerPushesAndPullsThroughTheProxy(t *testing.T) {
	dir := dockerTest(t)
	cert, pin, err := link.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := &registry.Server{
		Dir: t.TempDir(),
		Auth: func(r *http.Request) string {
			return map[bool]string{true: "gpubox"}[r.Header.Get("Authorization") == "Bearer tok"]
		},
		FreeBytes: func(string) (uint64, bool) { return 1 << 40, true },
	}
	mux := http.NewServeMux()
	mux.Handle("/v2/", reg)
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	acc := &registry.Access{URLs: []string{srv.URL}, Pin: pin, Token: "tok"}

	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM busybox:stable\nRUN echo built > /built\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	tag := "takt/registry-e2e:" + hex.EncodeToString(b)
	ctx := context.Background()
	defer func() { _, _ = docker(context.Background(), "image", "rm", "-f", tag) }()
	build := func() error {
		return dockerStream(ctx, os.Stderr, "build", "-q", "-t", tag, dir)
	}
	// With TAKT_WORKER_BIN set to a takt build, the push runs as the real
	// detached `takt worker push-image`; else in this process.
	real := os.Getenv("TAKT_WORKER_BIN") != ""
	var pushes []pushRequest
	if !real {
		oldPush := startPush
		startPush = func(p pushRequest) error { pushes = append(pushes, p); return nil }
		defer func() { startPush = oldPush }()
	}
	var log bytes.Buffer
	if err := builtImage(ctx, dockerImages{}, acc, tag, "takt/registry-e2e", build, &log); err != nil {
		t.Fatal(err)
	}
	t.Log(log.String())
	if !strings.Contains(log.String(), "in the background") {
		t.Fatalf("no push started:\n%s", log.String())
	}
	if !real {
		if err := pushBuilt(ctx, dockerImages{}, pushes[0]); err != nil {
			t.Fatal(err)
		}
	}
	_, hash, _ := strings.Cut(tag, ":")
	p, err := registry.OpenProxy(ctx, *acc)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	pushed := false
	for i := 0; i < 240 && !pushed; i++ {
		resp, err := http.Head("http://" + p.Addr + "/v2/takt/registry-e2e/manifests/" + hash + "-amd64")
		if err == nil {
			resp.Body.Close()
			pushed = resp.StatusCode == http.StatusOK
		}
		if !pushed {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if !pushed {
		t.Fatal("the background push never reached the registry")
	}
	if _, err := docker(ctx, "image", "rm", tag); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	err = builtImage(ctx, dockerImages{}, acc, tag, "takt/registry-e2e", func() error {
		t.Fatal("built again instead of pulling")
		return nil
	}, &log)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(log.String())
	if !(dockerImages{}).Has(ctx, tag) || !strings.Contains(log.String(), "pulled "+tag) {
		t.Fatalf("not pulled:\n%s", log.String())
	}
	if out, err := docker(ctx, "run", "--rm", tag, "cat", "/built"); err != nil || out != "built" {
		t.Fatalf("the pulled image doesn't run: %q %v", out, err)
	}
}
