package coord

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// A job's --artifact files go back into the submitter's checkout. A
// coordinator that runs as the submitter (a per-user install) writes them
// there itself, as before. One that runs as Takt's own account (a system
// install) never writes into a person's home: it keeps the files the
// worker sent, and the client, which runs as the person (takt run, takt
// wait, takt artifacts, MCP), fetches them and writes them into the
// checkout. A job submitted from another machine gets them the same way,
// written there by its client.

// artifactKeep is how long kept artifacts wait for their client.
const artifactKeep = 7 * 24 * time.Hour

var artifactJobID = regexp.MustCompile(`^[0-9A-Za-z._-]{1,128}$`)

// keepsArtifacts says whether j's artifacts wait for its client instead
// of being written into its checkout by the coordinator.
func (c *Coordinator) keepsArtifacts(j model.Job) bool {
	if c.alwaysKeepArtifacts || j.Submitter != "" {
		return true
	}
	sys, ok := paths.SystemInstall()
	return ok && filepath.Clean(c.stateDir) == filepath.Clean(sys.State)
}

func (c *Coordinator) artifactPath(jobID string) string {
	return filepath.Join(c.stateDir, "artifacts", jobID+".tar.gz")
}

// keepArtifacts stores a job's artifacts (a gzipped tar) for its client
// and returns the files in it; old ones nobody fetched go.
func (c *Coordinator) keepArtifacts(jobID string, data []byte) ([]string, error) {
	if !artifactJobID.MatchString(jobID) {
		return nil, fmt.Errorf("bad job id %q", jobID)
	}
	names, err := artifactNames(data)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(c.stateDir, "artifacts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > artifactKeep {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	tmp := c.artifactPath(jobID) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return nil, err
	}
	return names, os.Rename(tmp, c.artifactPath(jobID))
}

// artifactNames are the regular files in an artifacts tarball.
func artifactNames(data []byte) ([]string, error) {
	var names []string
	err := eachArtifact(data, func(rel string, _ []byte) error {
		names = append(names, rel)
		return nil
	})
	return names, err
}

// eachArtifact calls fn for each regular file in a gzipped tar, with its
// path cleaned and anything absolute or outside skipped.
func eachArtifact(data []byte, fn func(rel string, body []byte) error) error {
	if len(data) == 0 {
		return nil
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		rel := filepath.Clean(hdr.Name)
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		if err := fn(rel, body); err != nil {
			return err
		}
	}
}

// writeArtifacts writes an artifacts tarball's files under destRoot.
func writeArtifacts(destRoot string, data []byte) ([]string, error) {
	var written []string
	err := eachArtifact(data, func(rel string, body []byte) error {
		if err := writeArtifact(destRoot, rel, body); err != nil {
			return err
		}
		written = append(written, rel)
		return nil
	})
	return written, err
}

// serveArtifacts is GET /jobs/{id}/artifacts (the kept tarball, 404 when
// there is none) and DELETE, which its client sends once it wrote them.
func (c *Coordinator) serveArtifacts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !artifactJobID.MatchString(id) {
		http.Error(w, "bad job id", http.StatusBadRequest)
		return
	}
	p := c.artifactPath(id)
	if r.Method == http.MethodDelete {
		_ = os.Remove(p)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "no artifacts kept for "+id, http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	_, _ = w.Write(data)
}

// DeliverArtifacts writes the artifacts the coordinator kept for j into
// j's checkout, as this process's user (the person), and returns what it
// wrote: nothing when there were none, the coordinator wrote them itself,
// or they were delivered already.
func (c *Client) DeliverArtifacts(ctx context.Context, j model.Job) ([]string, error) {
	if len(j.Artifacts) == 0 || j.Here || j.WorkDir == "" {
		return nil, nil
	}
	req, err := c.newRequest(ctx, "GET", "/jobs/"+url.PathEscape(j.ID)+"/artifacts", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("fetching %s's artifacts: %s", j.ID, strings.TrimSpace(string(msg)))
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(j.WorkDir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%s's artifacts go to %s, which isn't a folder here: run takt artifacts %s on the machine that submitted it", j.ID, j.WorkDir, j.ID)
	}
	written, err := writeArtifacts(j.WorkDir, data)
	if err != nil {
		return written, err
	}
	if del, err := c.newRequest(ctx, "DELETE", "/jobs/"+url.PathEscape(j.ID)+"/artifacts", nil); err == nil {
		if resp, err := c.do(del); err == nil {
			resp.Body.Close()
		}
	}
	return written, nil
}
