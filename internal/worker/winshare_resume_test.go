package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// flakyBlobs serves one blob, honouring Range, and drops the connection
// after cut bytes of each of the first drops responses.
type flakyBlobs struct {
	data    []byte
	cut     int
	drops   int
	noRange bool

	mu     sync.Mutex
	ranges []string
}

func (s *flakyBlobs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.ranges = append(s.ranges, r.Header.Get("Range"))
	drop := s.drops > 0
	if drop {
		s.drops--
	}
	s.mu.Unlock()
	from := 0
	if rg := r.Header.Get("Range"); rg != "" && !s.noRange {
		fmt.Sscanf(rg, "bytes=%d-", &from)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(s.data)-1, len(s.data)))
		w.Header().Set("Content-Length", fmt.Sprint(len(s.data)-from))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", fmt.Sprint(len(s.data)))
	}
	body := s.data[from:]
	if drop {
		_, _ = w.Write(body[:min(s.cut, len(body))])
		w.(http.Flusher).Flush()
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
		return
	}
	_, _ = w.Write(body)
}

func (s *flakyBlobs) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ranges...)
}

func blobFor(data []byte) ociDescriptor {
	sum := sha256.Sum256(data)
	return ociDescriptor{Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: int64(len(data))}
}

func fastRetries(t *testing.T) {
	old := blobRetryDelays
	blobRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { blobRetryDelays = old })
}

// A dropped connection (the coordinator restarting for a deploy) resumes
// where it stopped, with a range request, instead of failing the pull.
func TestABlobDownloadResumesAfterTheConnectionDrops(t *testing.T) {
	fastRetries(t)
	data := bytes.Repeat([]byte("windows!"), 3<<20) // 24 MB: several buffers
	srv := &flakyBlobs{data: data, cut: 5 << 20, drops: 2}
	hs := httptest.NewServer(srv)
	defer hs.Close()
	dst := filepath.Join(t.TempDir(), "disk")
	var said []string
	say := func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }
	var last int64
	if err := fetchBlob(context.Background(), hs.URL, WinImageRepo, blobFor(data), dst, "", func(d, _ int64) { last = d }, say); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatal("the blob differs")
	}
	if got := srv.seen(); len(got) != 3 || got[0] != "" || got[1] != "bytes=5242880-" || got[2] != "bytes=10485760-" {
		t.Fatalf("ranges asked: %q", got)
	}
	if last != int64(len(data)) {
		t.Fatalf("progress ended at %d", last)
	}
	if len(said) != 2 || !strings.Contains(said[0], "stopped at 5 MB of 24 MB") {
		t.Fatalf("said %q", said)
	}
	if _, err := os.Stat(dst + ".part"); !os.IsNotExist(err) {
		t.Fatal("the partial file stayed")
	}
}

// What a failed pull left in its partial file is kept: the next pull asks
// only for the rest, and checks the digest over the whole blob.
func TestABlobDownloadResumesWhatAnEarlierPullLeft(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<20)
	srv := &flakyBlobs{data: data}
	hs := httptest.NewServer(srv)
	defer hs.Close()
	dir := t.TempDir()
	part := filepath.Join(dir, "part")
	_ = os.WriteFile(part, data[:7<<20], 0o644)
	dst := filepath.Join(dir, "disk")
	if err := fetchBlob(context.Background(), hs.URL, WinImageRepo, blobFor(data), dst, part, nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatal("the blob differs")
	}
	if got := srv.seen(); len(got) != 1 || got[0] != "bytes=7340032-" {
		t.Fatalf("ranges asked: %q", got)
	}

	// A partial file that doesn't match the blob fails its digest, and is
	// emptied so the next pull starts over.
	_ = os.WriteFile(part, []byte("not the blob"), 0o644)
	if err := fetchBlob(context.Background(), hs.URL, WinImageRepo, blobFor(data), dst, part, nil, nil); err == nil || !strings.Contains(err.Error(), "arrived as") {
		t.Fatalf("a corrupt partial file: %v", err)
	}
	if st, _ := os.Stat(part); st.Size() != 0 {
		t.Fatalf("the partial file kept %d bytes", st.Size())
	}
	if err := fetchBlob(context.Background(), hs.URL, WinImageRepo, blobFor(data), dst, part, nil, nil); err != nil {
		t.Fatalf("the try after: %v", err)
	}
}

// A registry that ignores Range sends the whole blob, which then starts
// over; a refusal (404) fails at once, without retries.
func TestABlobDownloadCopesWithoutRanges(t *testing.T) {
	fastRetries(t)
	data := bytes.Repeat([]byte("x"), 6<<20)
	srv := &flakyBlobs{data: data, cut: 1 << 20, drops: 1, noRange: true}
	hs := httptest.NewServer(srv)
	defer hs.Close()
	dst := filepath.Join(t.TempDir(), "disk")
	if err := fetchBlob(context.Background(), hs.URL, WinImageRepo, blobFor(data), dst, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatal("the blob differs")
	}

	gone := httptest.NewServer(http.NotFoundHandler())
	defer gone.Close()
	n := 0
	if err := fetchBlob(context.Background(), gone.URL, WinImageRepo, blobFor(data), dst+"2", "", nil, func(string, ...any) { n++ }); err == nil || n != 0 {
		t.Fatalf("a 404: %v after %d retries", err, n)
	}
}

// The pull's log says how far it is and how fast it goes.
func TestThePullLogsItsThroughput(t *testing.T) {
	var said []string
	r := &pullRate{what: "pulling the Windows image", every: 30 * time.Second, say: func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }}
	r.tell(1<<30, 10<<30)              // resumed at 1 GB
	r.at = r.at.Add(-30 * time.Second) // 30 s later...
	r.tell(1<<30+30*(200<<20), 10<<30) // ...6 GB more at 200 MB/s
	want := "pulling the Windows image: 6.9 GB of 10.0 GB, 200 MB/s, about 16 s left"
	if len(said) != 1 || said[0] != want {
		t.Fatalf("said %q, want %q", said, want)
	}
	if s := r.summary(10 << 30); !strings.Contains(s, "downloaded 9.0 GB in") || !strings.Contains(s, "1.0 GB was here from an earlier try") {
		t.Fatalf("summary %q", s)
	}
}
