package coord

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"takt.now/takt/internal/model"
)

// A coordinator installed from a release has its own build only, and a
// machine of another kind joining it (a Mac joining a Linux coordinator)
// needs its own. The coordinator fetches that build from the release of
// its own version, once, checks it against the release's checksums, and
// keeps it in BinDir, where it serves it from then on, to the join line and
// to updates. A development build has no release, and says where to put
// the build instead.

// releaseVersion matches the versions a release has: 0.2.0, 0.2.0-rc.1;
// never a development build (0.1.0-dev, 0.1.0+37a220a).
var releaseVersion = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)

// releaseBase is where the release of version is: TAKT_RELEASE_URL, as the
// installer reads it, else GitHub's.
func releaseBase(version string) string {
	if u := os.Getenv("TAKT_RELEASE_URL"); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "https://github.com/crmne/takt/releases/download/v" + version
}

var releaseFetches sync.Mutex

// releaseClient fetches release files; tests replace it.
var releaseClient = &http.Client{Timeout: 3 * time.Minute}

// fetchReleaseBuild puts file, a name binaryName matches, in BinDir from
// this coordinator's release, and returns its path.
func fetchReleaseBuild(ctx context.Context, file string) (string, error) {
	version := model.BuildVersion
	if !releaseVersion.MatchString(version) || strings.HasSuffix(version, "-dev") {
		return "", fmt.Errorf("this coordinator is a development build (%s), with no release to fetch it from", version)
	}
	m := binaryName.FindStringSubmatch(file)
	if m == nil {
		return "", fmt.Errorf("no such build: %s", file)
	}
	goos, arch, member, ext := m[1], m[2], "takt", "tar.gz"
	if goos == "" {
		goos, arch, member, ext = "windows", m[4], "takt.exe", "zip"
		if m[3] != "" {
			member = "takt-worker.exe"
		}
	}
	releaseFetches.Lock()
	defer releaseFetches.Unlock()
	dst := filepath.Join(BinDir(), file)
	if _, err := os.Stat(dst); err == nil {
		return dst, nil // another request fetched it meanwhile
	}
	base := releaseBase(version)
	archive := fmt.Sprintf("takt_%s_%s_%s.%s", version, goos, arch, ext)
	data, err := releaseGet(ctx, base+"/"+archive, 300<<20)
	if err != nil {
		return "", err
	}
	sums, err := releaseGet(ctx, base+"/checksums.txt", 1<<20)
	if err != nil {
		return "", err
	}
	if err := checkSum(sums, archive, data); err != nil {
		return "", err
	}
	bin, err := extractMember(data, ext, member)
	if err != nil {
		return "", fmt.Errorf("%s: %w", archive, err)
	}
	if err := os.MkdirAll(BinDir(), 0o755); err != nil {
		return "", err
	}
	tmp := dst + ".download"
	if err := os.WriteFile(tmp, bin, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	fmt.Fprintf(os.Stderr, "takt: fetched %s from %s for the machines that join\n", file, base)
	return dst, nil
}

func releaseGet(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := releaseClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// checkSum checks data, the release's file name, against its line in sums.
func checkSum(sums []byte, name string, data []byte) error {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			got := sha256.Sum256(data)
			if hex.EncodeToString(got[:]) != f[0] {
				return fmt.Errorf("%s doesn't match the release's checksum", name)
			}
			return nil
		}
	}
	return fmt.Errorf("the release's checksums.txt doesn't list %s", name)
}

// extractMember is the file name at the root of a release archive.
func extractMember(data []byte, ext, name string) ([]byte, error) {
	if ext == "zip" {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if strings.TrimPrefix(f.Name, "./") == name {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(rc)
			}
		}
		return nil, fmt.Errorf("no %s in it", name)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("no %s in it", name)
		}
		if err != nil {
			return nil, err
		}
		if strings.TrimPrefix(h.Name, "./") == name && h.Typeflag == tar.TypeReg {
			return io.ReadAll(tr)
		}
	}
}
