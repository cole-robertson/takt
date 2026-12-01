//go:build !windows

package worker

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"takt.now/takt/internal/registry"
)

// The leaseholder pushes the image to the coordinator's registry as an OCI
// artifact; another host pulls the same files and the image's config back.
// The registry checks the tag's architecture against the config.
func TestWindowsImageRoundTripsThroughTheRegistry(t *testing.T) {
	reg := &registry.Server{Dir: t.TempDir(), Auth: func(*http.Request) string { return "workstation" }, MinFreeBytes: 1}
	srv := httptest.NewServer(reg)
	defer srv.Close()

	src := t.TempDir()
	disk := bytes.Repeat([]byte("qcow"), 300000)
	_ = os.WriteFile(filepath.Join(src, "vars.fd"), []byte("vars"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "id_ed25519"), []byte("key"), 0o600)
	share := filepath.Join(src, "share")
	_ = os.MkdirAll(share, 0o755)
	_ = os.WriteFile(filepath.Join(share, "disk.qcow2"), disk, 0o644)
	img := winImage{Format: winImageFormat, BuiltAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Windows: "Microsoft Windows [Version 10.0.26200]", HostKey: "ssh-ed25519 AAAA", Dir: src}
	tag := WinImageTag(winImageFormat, "amd64")

	var last, total int64
	if err := pushWindowsImage(context.Background(), srv.URL, img, share, tag, func(d, tt int64) { last, total = d, tt }); err != nil {
		t.Fatal(err)
	}
	if last != total || total == 0 {
		t.Fatalf("progress %d of %d", last, total)
	}
	if !reg.HasTag(WinImageRepo, tag) || reg.HasTag(WinImageRepo, WinImageTag(winImageFormat, "arm64")) {
		t.Fatal("tags")
	}
	// Pushing again uploads nothing new.
	if err := pushWindowsImage(context.Background(), srv.URL, img, share, tag, nil); err != nil {
		t.Fatal(err)
	}

	dst := t.TempDir()
	got, err := pullWindowsImage(context.Background(), srv.URL, tag, dst, filepath.Join(t.TempDir(), "pull"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Windows != img.Windows || got.HostKey != img.HostKey || !got.BuiltAt.Equal(img.BuiltAt) || got.Dir != dst {
		t.Fatalf("config %+v", got)
	}
	for name, want := range map[string][]byte{"disk-shared.qcow2": disk, "vars.fd": []byte("vars"), "id_ed25519": []byte("key")} {
		if b, _ := os.ReadFile(filepath.Join(dst, name)); !bytes.Equal(b, want) {
			t.Errorf("%s differs", name)
		}
	}
	if st, _ := os.Stat(filepath.Join(dst, "id_ed25519")); st.Mode().Perm() != 0o600 {
		t.Errorf("the key is %v", st.Mode().Perm())
	}

	// The registry says whether it can hold an image of a size.
	if !reg.Fits(1) || reg.Fits(1<<62) {
		t.Fatal("Fits")
	}
}
