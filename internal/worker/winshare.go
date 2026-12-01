package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The Windows image is built once in the fleet and shared through the
// coordinator's registry, as an OCI artifact: the disk as a compressed
// qcow2, the firmware's variables, the image's SSH key, and image.json as
// its config. The coordinator only stores the blobs; KVM hosts pull them
// and unpack the disk. The tag names the image's format and architecture,
// so a host never pulls one it can't use.

const (
	winArtifactType = "application/vnd.takt.windows-image.v1"
	winConfigType   = "application/vnd.takt.windows-image.config.v1+json"
	winLayerType    = "application/octet-stream"
	ociManifestType = "application/vnd.oci.image.manifest.v1+json"
)

// winImageConfig is the artifact's config: image.json, plus what the
// registry checks a tag against.
type winImageConfig struct {
	Architecture string   `json:"architecture"`
	OS           string   `json:"os"`
	Image        winImage `json:"image"`
	// Project is set for a project's image: an overlay of Image's disk.
	Project *winProjectImage `json:"project,omitempty"`
}

type ociDescriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type ociManifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	ArtifactType  string          `json:"artifactType,omitempty"`
	Config        ociDescriptor   `json:"config"`
	Layers        []ociDescriptor `json:"layers"`
}

const titleKey = "org.opencontainers.image.title"

// winShareFiles are the image's files the artifact carries, by title.
var winShareFiles = []string{"disk.qcow2", "vars.fd", "id_ed25519"}

func fileSHA256(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), n, nil
}

// progressReader reports how much of a body went through.
type progressReader struct {
	r     io.Reader
	done  int64
	total int64
	last  time.Time
	tell  func(done, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if p.tell != nil && (time.Since(p.last) > 2*time.Second || err == io.EOF) {
		p.tell(p.done, p.total)
		p.last = time.Now()
	}
	return n, err
}

// pushBlob uploads a file to base's registry (monolithic upload), unless
// it is there already.
func pushBlob(ctx context.Context, base, repo, path, digest string, size int64, tell func(done, total int64)) error {
	if resp, err := regDo(ctx, "HEAD", base+"/v2/"+repo+"/blobs/"+digest, nil, 0, ""); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
	}
	resp, err := regDo(ctx, "POST", base+"/v2/"+repo+"/blobs/uploads/", nil, 0, "")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("start upload: %s", resp.Status)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "http") {
		loc = base + loc
	}
	sep := "?"
	if strings.Contains(loc, "?") {
		sep = "&"
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	resp, err = regDo(ctx, "PUT", loc+sep+"digest="+digest, &progressReader{r: f, total: size, tell: tell}, size, winLayerType)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("upload %s: %s %s", filepath.Base(path), resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

func regDo(ctx context.Context, method, url string, body io.Reader, size int64, ctype string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Accept", ociManifestType)
	return http.DefaultClient.Do(req)
}

// pushWindowsImage uploads the image in dir (its disk already compressed
// into share/) to base's registry under tag.
func pushWindowsImage(ctx context.Context, base string, img winImage, shareDir, tag string, tell func(done, total int64)) error {
	paths := map[string]string{}
	for _, t := range winShareFiles {
		paths[t] = filepath.Join(img.Dir, t)
	}
	paths["disk.qcow2"] = filepath.Join(shareDir, "disk.qcow2")
	return pushWinArtifact(ctx, base, WinImageRepo, tag, winImageConfig{Image: img}, winShareFiles, paths, shareDir, tell)
}

// pushWinArtifact uploads files (titles, in order, from paths) and cfg as
// tag of repo; the config file is written to shareDir first.
func pushWinArtifact(ctx context.Context, base, repo, tag string, c winImageConfig, titles []string, paths map[string]string, shareDir string, tell func(done, total int64)) error {
	c.Architecture = strings.TrimPrefix(tag[strings.LastIndex(tag, "-"):], "-")
	c.OS = "windows"
	cfg, _ := json.Marshal(c)
	cfgPath := filepath.Join(shareDir, "config.json")
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		return err
	}
	type file struct {
		title, path, digest string
		size                int64
	}
	var files []file
	var total, sent int64
	for _, t := range titles {
		p := paths[t]
		d, n, err := fileSHA256(p)
		if err != nil {
			return err
		}
		files = append(files, file{t, p, d, n})
		total += n
	}
	m := ociManifest{SchemaVersion: 2, MediaType: ociManifestType, ArtifactType: winArtifactType}
	for _, f := range files {
		if err := pushBlob(ctx, base, repo, f.path, f.digest, f.size, func(done, _ int64) {
			if tell != nil {
				tell(sent+done, total)
			}
		}); err != nil {
			return err
		}
		sent += f.size
		m.Layers = append(m.Layers, ociDescriptor{MediaType: winLayerType, Digest: f.digest, Size: f.size, Annotations: map[string]string{titleKey: f.title}})
	}
	cd, cn, err := fileSHA256(cfgPath)
	if err != nil {
		return err
	}
	if err := pushBlob(ctx, base, repo, cfgPath, cd, cn, nil); err != nil {
		return err
	}
	m.Config = ociDescriptor{MediaType: winConfigType, Digest: cd, Size: cn}
	body, _ := json.Marshal(m)
	resp, err := regDo(ctx, "PUT", base+"/v2/"+repo+"/manifests/"+tag, bytes.NewReader(body), int64(len(body)), ociManifestType)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("put manifest: %s %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// pullWindowsImage fetches tag's image from base's registry into vdir: the
// files as the artifact names them (the disk still compressed) and the
// image's config. Blobs download through parts (see pullWinArtifact).
func pullWindowsImage(ctx context.Context, base, tag, vdir, parts string, tell func(done, total int64), say func(string, ...any)) (winImage, error) {
	cfg, err := pullWinArtifact(ctx, base, WinImageRepo, tag, vdir, parts, tell, say)
	if err != nil {
		return winImage{}, err
	}
	_ = os.Chmod(filepath.Join(vdir, "id_ed25519"), 0o600)
	img := cfg.Image
	img.Dir = vdir
	return img, nil
}

// pullWinArtifact fetches tag of repo into vdir (the disk as
// disk-shared.qcow2) and returns its config. With parts set, each blob
// downloads into parts/<digest> first, which a failed pull leaves for the
// next one to resume; partial blobs the artifact doesn't name are removed.
// say, if set, hears about resumed downloads.
func pullWinArtifact(ctx context.Context, base, repo, tag, vdir, parts string, tell func(done, total int64), say func(string, ...any)) (winImageConfig, error) {
	var img winImageConfig
	resp, err := regDo(ctx, "GET", base+"/v2/"+repo+"/manifests/"+tag, nil, 0, "")
	if err != nil {
		return img, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return img, fmt.Errorf("manifest %s: %s", tag, resp.Status)
	}
	var m ociManifest
	if err := json.Unmarshal(raw, &m); err != nil || m.ArtifactType != winArtifactType {
		return img, fmt.Errorf("%s isn't a Windows image", tag)
	}
	partOf := func(d ociDescriptor) string {
		if parts == "" || !digestHex.MatchString(d.Digest) {
			return ""
		}
		return filepath.Join(parts, strings.TrimPrefix(d.Digest, "sha256:"))
	}
	if parts != "" {
		if err := os.MkdirAll(parts, 0o755); err != nil {
			return img, err
		}
		keep := map[string]bool{}
		for _, l := range append([]ociDescriptor{m.Config}, m.Layers...) {
			keep[strings.TrimPrefix(l.Digest, "sha256:")] = true
		}
		entries, _ := os.ReadDir(parts)
		for _, e := range entries {
			if !keep[e.Name()] {
				_ = os.RemoveAll(filepath.Join(parts, e.Name()))
			}
		}
	}
	cfgPath := filepath.Join(vdir, "config.json")
	if err := fetchBlob(ctx, base, repo, m.Config, cfgPath, partOf(m.Config), nil, nil); err != nil {
		return img, err
	}
	var cfg winImageConfig
	if b, err := os.ReadFile(cfgPath); err != nil || json.Unmarshal(b, &cfg) != nil {
		return img, fmt.Errorf("the image's config: %v", err)
	}
	var total, got int64
	for _, l := range m.Layers {
		total += l.Size
	}
	for _, l := range m.Layers {
		title := l.Annotations[titleKey]
		if title != filepath.Base(title) || title == "" {
			return img, fmt.Errorf("a layer without a usable name")
		}
		dst := filepath.Join(vdir, title)
		if title == "disk.qcow2" {
			dst = filepath.Join(vdir, "disk-shared.qcow2")
		}
		base0 := got
		if err := fetchBlob(ctx, base, repo, l, dst, partOf(l), func(done, _ int64) {
			if tell != nil {
				tell(base0+done, total)
			}
		}, say); err != nil {
			return img, err
		}
		got += l.Size
	}
	return cfg, nil
}

var digestHex = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// blobBuffer is how much a blob download reads before it writes: large
// sequential writes, which Windows and its virus scanner's filter on every
// write take far better than io.Copy's 32 KB.
const blobBuffer = 4 << 20

// blobRetryDelays are the pauses before a blob download resumes after its
// connection dropped (the coordinator restarting for a deploy, a cable):
// about two minutes in all before the pull fails. Progress resets them.
var blobRetryDelays = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 60 * time.Second}

// errNoRange is a registry answering a range request with the whole blob.
var errNoRange = errors.New("the registry sent the whole blob for a range")

// blobStatusError is a registry's refusal; only its 5xx are worth retrying.
type blobStatusError struct {
	digest, status string
	code           int
}

func (e *blobStatusError) Error() string { return fmt.Sprintf("blob %s: %s", e.digest, e.status) }

// blobWriteError is this machine failing to store what arrived (a full
// disk): never worth retrying.
type blobWriteError struct{ err error }

func (e *blobWriteError) Error() string { return e.err.Error() }
func (e *blobWriteError) Unwrap() error { return e.err }

// fetchBlob downloads one blob to dst, hashing it as it streams, and checks
// its digest. The bytes go to part first (dst+".part" when part is ""),
// resumed with a range request from what is there already: after a dropped
// connection within this fetch, and after a failed pull when part outlives
// it. say, if set, hears about resumes.
func fetchBlob(ctx context.Context, base, repo string, d ociDescriptor, dst, part string, tell func(done, total int64), say func(string, ...any)) error {
	if part == "" {
		part = dst + ".part"
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, blobBuffer)
	h := sha256.New()
	have, err := io.CopyBuffer(h, struct{ io.Reader }{f}, buf) // what an earlier pull left, hashed again
	if err != nil {
		return err
	}
	restart := func() error {
		have = 0
		h.Reset()
		if err := f.Truncate(0); err != nil {
			return err
		}
		_, err := f.Seek(0, io.SeekStart)
		return err
	}
	if have > d.Size {
		if err := restart(); err != nil {
			return err
		}
	}
	if have > 0 && say != nil {
		say("resuming %s at %s of %s", shortDigest(d.Digest), humanBytes(have), humanBytes(d.Size))
	}
	if tell != nil {
		tell(have, d.Size)
	}
	failures := 0
	for have < d.Size {
		n, err := fetchBlobRange(ctx, base, repo, d, have, f, h, buf, tell)
		have += n
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var se *blobStatusError
		var we *blobWriteError
		switch {
		case errors.Is(err, errNoRange):
			if err := restart(); err != nil {
				return err
			}
			continue
		case errors.As(err, &we), errors.As(err, &se) && se.code < 500:
			return err
		}
		if n > 0 {
			failures = 0
		}
		if failures >= len(blobRetryDelays) {
			return err
		}
		wait := blobRetryDelays[failures]
		failures++
		if say != nil {
			say("the download of %s stopped at %s of %s (%s); resuming in %s", shortDigest(d.Digest), humanBytes(have), humanBytes(d.Size), firstLine(err.Error()), wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != d.Digest {
		_ = f.Truncate(0) // the next try starts over
		return fmt.Errorf("%s arrived as %s", d.Digest, got)
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(part, dst)
}

// fetchBlobRange appends the blob from byte from on to f and h, and says
// how many bytes it added. It ends without an error only at the blob's end.
func fetchBlobRange(ctx context.Context, base, repo string, d ociDescriptor, from int64, f, h io.Writer, buf []byte, tell func(done, total int64)) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/v2/"+repo+"/blobs/"+d.Digest, nil)
	if err != nil {
		return 0, err
	}
	if from > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	switch {
	case from > 0 && resp.StatusCode == http.StatusPartialContent:
		if !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", from)) {
			return 0, errNoRange
		}
	case from > 0 && resp.StatusCode == http.StatusOK:
		return 0, errNoRange
	case resp.StatusCode != http.StatusOK:
		return 0, &blobStatusError{d.Digest, resp.Status, resp.StatusCode}
	}
	var got int64
	last := time.Now()
	for {
		n, rerr := io.ReadFull(resp.Body, buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return got, &blobWriteError{err}
			}
			h.Write(buf[:n])
			got += int64(n)
			if tell != nil && time.Since(last) >= time.Second {
				tell(from+got, d.Size)
				last = time.Now()
			}
		}
		switch {
		case rerr == io.EOF || rerr == io.ErrUnexpectedEOF:
			if tell != nil {
				tell(from+got, d.Size)
			}
			if from+got < d.Size {
				return got, io.ErrUnexpectedEOF
			}
			return got, nil
		case rerr != nil:
			return got, rerr
		}
	}
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	return d[:min(len(d), 12)]
}

// pullRate logs how a download goes, once every interval: "pulling the
// Windows image: 3.1 GB of 9.3 GB, 210 MB/s, about 30 s left".
type pullRate struct {
	what  string
	every time.Duration
	say   func(string, ...any)
	start time.Time
	first int64 // what was here when it started (a resumed download)
	at    time.Time
	done  int64
	begun bool
}

func (r *pullRate) tell(done, total int64) {
	now := time.Now()
	if !r.begun {
		r.begun, r.start, r.at, r.first, r.done = true, now, now, done, done
		return
	}
	if now.Sub(r.at) < r.every || done >= total {
		return
	}
	rate := float64(done-r.done) / now.Sub(r.at).Seconds()
	msg := fmt.Sprintf("%s: %s of %s, %s/s", r.what, humanBytes(done), humanBytes(total), humanBytes(int64(rate)))
	if rate > 0 {
		msg += ", about " + roughDuration(time.Duration(float64(total-done)/rate*float64(time.Second))) + " left"
	}
	r.say("%s", msg)
	r.at, r.done = now, done
}

// summary is the download's last line: how much came, in how long, how fast.
func (r *pullRate) summary(total int64) string {
	el := time.Since(r.start)
	got := total - r.first
	msg := fmt.Sprintf("downloaded %s in %s", humanBytes(got), el.Round(time.Second))
	if el > 0 {
		msg += fmt.Sprintf(", %s/s", humanBytes(int64(float64(got)/el.Seconds())))
	}
	if r.first > 0 {
		msg += fmt.Sprintf("; %s was here from an earlier try", humanBytes(r.first))
	}
	return msg
}

func roughDuration(d time.Duration) string {
	switch {
	case d < 90*time.Second:
		return fmt.Sprintf("%d s", int(d.Seconds()+0.5))
	case d < 90*time.Minute:
		return fmt.Sprintf("%d min", int(d.Minutes()+0.5))
	}
	return fmt.Sprintf("%.1f h", d.Hours())
}
