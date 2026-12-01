//go:build !windows

package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
// image's config.
func pullWindowsImage(ctx context.Context, base, tag, vdir string, tell func(done, total int64)) (winImage, error) {
	cfg, err := pullWinArtifact(ctx, base, WinImageRepo, tag, vdir, tell)
	if err != nil {
		return winImage{}, err
	}
	_ = os.Chmod(filepath.Join(vdir, "id_ed25519"), 0o600)
	img := cfg.Image
	img.Dir = vdir
	return img, nil
}

// pullWinArtifact fetches tag of repo into vdir (the disk as
// disk-shared.qcow2) and returns its config.
func pullWinArtifact(ctx context.Context, base, repo, tag, vdir string, tell func(done, total int64)) (winImageConfig, error) {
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
	cfgPath := filepath.Join(vdir, "config.json")
	if err := fetchBlob(ctx, base, repo, m.Config, cfgPath, nil); err != nil {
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
		if err := fetchBlob(ctx, base, repo, l, dst, func(done, _ int64) {
			if tell != nil {
				tell(base0+done, total)
			}
		}); err != nil {
			return img, err
		}
		got += l.Size
	}
	return cfg, nil
}

// fetchBlob downloads one blob to dst and checks its digest.
func fetchBlob(ctx context.Context, base, repo string, d ociDescriptor, dst string, tell func(done, total int64)) error {
	resp, err := regDo(ctx, "GET", base+"/v2/"+repo+"/blobs/"+d.Digest, nil, 0, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("blob %s: %s", d.Digest, resp.Status)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), &progressReader{r: resp.Body, total: d.Size, tell: tell})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != d.Digest {
		return fmt.Errorf("%s arrived as %s", d.Digest, got)
	}
	return nil
}
