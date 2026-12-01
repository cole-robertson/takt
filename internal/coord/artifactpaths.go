package coord

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"path"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/model"
)

// A job's --artifact patterns are relative to the directory it was
// submitted from, as the person typed them, and its artifacts are written
// back there (its WorkDir). Workers match patterns and pack files from the
// root of the job's checkout, in every way a job runs (a container, a
// Linux, macOS or Windows VM), so for a job submitted from a subdirectory
// of its repository the coordinator puts that subdirectory (WorkSubdir) in
// front of each pattern it sends, and takes it off the files it gets back.

// artifactSubdir is the slash-separated subdirectory of the checkout j's
// patterns are relative to, "" for its root. A job without a snapshot runs
// in its WorkDir itself.
// A job with repositories beside its own (--with) has its checkout at
// RepoPath under the root, so that comes first.
func artifactSubdir(j model.Job) string {
	if j.SnapshotRef == "" || j.RepoID == "" {
		return ""
	}
	sub := ""
	if j.WorkSubdir != "" {
		sub = path.Clean(filepath.ToSlash(j.WorkSubdir))
		if sub == "." || sub == ".." || path.IsAbs(sub) || strings.HasPrefix(sub, "../") {
			sub = ""
		}
	}
	if len(j.With) > 0 && j.RepoPath != "" {
		sub = path.Join(j.RepoPath, sub)
	}
	return sub
}

// workerArtifactPatterns are j's patterns as a worker matches them, from
// the root of its checkout.
func workerArtifactPatterns(j model.Job) []string {
	sub := artifactSubdir(j)
	if sub == "" || len(j.Artifacts) == 0 {
		return j.Artifacts
	}
	out := make([]string, 0, len(j.Artifacts))
	for _, p := range j.Artifacts {
		out = append(out, path.Join(sub, filepath.ToSlash(p)))
	}
	return out
}

// artifactsFromSubmitDir rewrites a worker's artifacts tarball, whose paths
// are from the checkout's root, to paths from the directory j was
// submitted from. Files outside it are left out: they would land outside
// the directory the client writes into.
func artifactsFromSubmitDir(j model.Job, data []byte) ([]byte, error) {
	sub := artifactSubdir(j)
	if sub == "" || len(data) == 0 {
		return data, nil
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	n := 0
	err := eachArtifact(data, func(rel string, body []byte) error {
		rel = filepath.ToSlash(rel)
		if !strings.HasPrefix(rel, sub+"/") {
			return nil
		}
		n++
		if err := tw.WriteHeader(&tar.Header{Name: strings.TrimPrefix(rel, sub+"/"), Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	return buf.Bytes(), nil
}
