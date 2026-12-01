package coord

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

// A coordinator installed from a release fetches the build a machine of
// another kind needs from its own release, checked against its checksums,
// and serves it from BinDir after.
func TestCoordinatorFetchesAnotherOSBuildFromItsRelease(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := model.BuildVersion
	model.BuildVersion = "1.2.3"
	t.Cleanup(func() { model.BuildVersion = old })

	var tgz, zbuf bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{{"./README.md", "readme"}, {"./takt", "darwin takt"}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(f.body))
	}
	_ = tw.Close()
	_ = gz.Close()
	zw := zip.NewWriter(&zbuf)
	for _, f := range []struct{ name, body string }{{"takt.exe", "windows takt"}, {"takt-worker.exe", "windowless takt"}} {
		w, _ := zw.Create(f.name)
		_, _ = w.Write([]byte(f.body))
	}
	_ = zw.Close()
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	files := map[string][]byte{
		"takt_1.2.3_darwin_arm64.tar.gz": tgz.Bytes(),
		"takt_1.2.3_windows_amd64.zip":   zbuf.Bytes(),
		"takt_1.2.3_linux_arm64.tar.gz":  []byte("tampered"),
	}
	sums := fmt.Sprintf("%s  takt_1.2.3_darwin_arm64.tar.gz\n%s  takt_1.2.3_windows_amd64.zip\n%s  takt_1.2.3_linux_arm64.tar.gz\n",
		sum(tgz.Bytes()), sum(zbuf.Bytes()), strings.Repeat("0", 64))
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets++
		name := strings.TrimPrefix(r.URL.Path, "/v1.2.3/")
		if name == "checksums.txt" {
			_, _ = w.Write([]byte(sums))
			return
		}
		if b, ok := files[name]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("TAKT_RELEASE_URL", srv.URL+"/v1.2.3")

	ctx := context.Background()
	for file, want := range map[string]string{
		"takt-darwin-arm64":             "darwin takt",
		"takt-windows-amd64.exe":        "windows takt",
		"takt-worker-windows-amd64.exe": "windowless takt",
	} {
		p, err := fetchReleaseBuild(ctx, file)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if b, _ := os.ReadFile(p); string(b) != want {
			t.Fatalf("%s: %q", file, b)
		}
	}
	before := gets
	if _, err := fetchReleaseBuild(ctx, "takt-darwin-arm64"); err != nil || gets != before {
		t.Fatalf("fetched again (%d gets): %v", gets-before, err)
	}
	if _, err := fetchReleaseBuild(ctx, "takt-linux-arm64"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("a build that doesn't match its checksum: %v", err)
	}
	model.BuildVersion = "1.2.3+abcdef0"
	if _, err := fetchReleaseBuild(ctx, "takt-darwin-amd64"); err == nil || !strings.Contains(err.Error(), "development build") {
		t.Fatalf("a development build: %v", err)
	}
}
