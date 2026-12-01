package worker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/registry"
)

// TestPullThroughput measures a blob pull the way a host pulls the Windows
// image: from a registry served over TLS with a pinned key, as the
// coordinator serves it, to a file whose digest is checked. It runs only
// with TAKT_PULL_BENCH_MB set (the blob's size), e.g.
//
//	TAKT_PULL_BENCH_MB=4096 go test ./internal/worker -run TestPullThroughput -v
func TestPullThroughput(t *testing.T) {
	mb, _ := strconv.Atoi(os.Getenv("TAKT_PULL_BENCH_MB"))
	if mb <= 0 {
		t.Skip("set TAKT_PULL_BENCH_MB to run")
	}
	cert, pin, err := link.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := &registry.Server{Dir: t.TempDir(), Auth: func(*http.Request) string { return "bench" }, MinFreeBytes: 1}
	digest := writeBenchBlob(t, reg.Dir, int64(mb)<<20)
	srv := httptest.NewUnstartedServer(reg)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	acc := registry.Access{URLs: []string{srv.URL}, Pin: pin, Token: "t"}
	d := ociDescriptor{Digest: digest, Size: int64(mb) << 20}
	dst := filepath.Join(t.TempDir(), "blob")
	pull := func(how, base string) {
		_ = os.Remove(dst)
		t0 := time.Now()
		if err := fetchBlob(context.Background(), base, WinImageRepo, d, dst, "", nil, nil); err != nil {
			t.Fatal(err)
		}
		el := time.Since(t0)
		t.Logf("%s: pulled %d MB in %s: %.0f MB/s", how, mb, el.Round(time.Millisecond), float64(mb)/el.Seconds())
	}
	for i := 0; i < 2; i++ {
		p, err := registry.OpenProxy(context.Background(), acc)
		if err != nil {
			t.Fatal(err)
		}
		pull("through the worker's loopback proxy", "http://"+p.Addr)
		p.Close()
	}
	// The same TLS connection without the proxy in between.
	old := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: link.PinnedTransport(pin)}
	defer func() { http.DefaultClient = old }()
	pull("straight to the registry over TLS", srv.URL)
}

// writeBenchBlob puts size random bytes into the registry's blob store and
// returns their digest.
func writeBenchBlob(t *testing.T, dir string, size int64) string {
	t.Helper()
	tmp := filepath.Join(dir, "bench.tmp")
	f, err := os.Create(tmp)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	chunk := make([]byte, 4<<20)
	_, _ = rand.Read(chunk)
	for left := size; left > 0; left -= int64(len(chunk)) {
		b := chunk[:min(int64(len(chunk)), left)]
		chunk[0]++ // no two chunks alike
		if _, err := io.MultiWriter(f, h).Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	hexsum := hex.EncodeToString(h.Sum(nil))
	p := filepath.Join(dir, "blobs", "sha256", hexsum)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + hexsum
}
