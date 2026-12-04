package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeTakt is a takt that says it is version, and otherwise prints how it
// was called.
func fakeTakt(version string) string {
	return "#!/bin/sh\n[ \"$1\" = version ] && { echo " + version + "; exit 0; }\necho \"wizard: $*\"\n"
}

// tarGz writes an archive holding takt (fakeTakt) at path.
func tarGz(t *testing.T, path, version string) {
	t.Helper()
	tarGzBody(t, path, fakeTakt(version))
}

// tarGzBody writes an archive holding a takt that is the script body.
func tarGzBody(t *testing.T, path, body string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "takt", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []interface{ Close() error }{tw, gz, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// installScript runs install.sh with args and env, and returns what it
// printed and whether it succeeded.
func installScript(t *testing.T, env []string, args ...string) (string, bool) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	cmd := exec.Command(sh, append([]string{"../../install.sh"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func scriptArch(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh runs in a POSIX shell")
	}
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" {
		t.Skip("install.sh supports amd64 and arm64")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	return arch
}

// install.sh installs only what the release's checksums.txt vouches for:
// a mismatch, a missing line or a missing file stops it, with nothing
// installed.
func TestInstallScriptChecksums(t *testing.T) {
	arch := scriptArch(t)
	dir := t.TempDir()
	rel := filepath.Join(dir, "rel")
	if err := os.MkdirAll(rel, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := "takt_9.9.9_" + runtime.GOOS + "_" + arch + ".tar.gz"
	tarGz(t, filepath.Join(rel, archive), "9.9.9")
	installDir := filepath.Join(dir, "bin")
	env := []string{"TAKT_VERSION=9.9.9", "TAKT_RELEASE_URL=file://" + rel, "TAKT_INSTALL_DIR=" + installDir, "HOME=" + dir}
	sums := filepath.Join(rel, "checksums.txt")

	// No checksums.txt.
	out, ok := installScript(t, env, "--no-wizard")
	if ok || !strings.Contains(out, "checksums.txt, so "+archive+" can't be verified") {
		t.Errorf("no checksums file: ok=%v\n%s", ok, out)
	}
	// No line for the archive.
	if err := os.WriteFile(sums, []byte("0000  takt_9.9.9_other.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, ok = installScript(t, env, "--no-wizard")
	if ok || !strings.Contains(out, "has no line for "+archive) {
		t.Errorf("no line: ok=%v\n%s", ok, out)
	}
	// The wrong checksum.
	if err := os.WriteFile(sums, []byte(strings.Repeat("ab", 32)+"  "+archive+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, ok = installScript(t, env, "--no-wizard")
	if ok || !strings.Contains(out, "doesn't match the release's checksum") {
		t.Errorf("mismatch: ok=%v\n%s", ok, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "takt")); err == nil {
		t.Fatal("a download that failed its check was installed")
	}
	// The right one, as sha256sum writes it.
	if err := os.WriteFile(sums, []byte(sha256File(t, filepath.Join(rel, archive))+"  "+archive+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, ok = installScript(t, env, "--no-wizard")
	if !ok || !strings.Contains(out, "Installed takt 9.9.9") {
		t.Errorf("a verified download: ok=%v\n%s", ok, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "takt")); err != nil {
		t.Errorf("not installed: %v", err)
	}
}

// The installer said ~/.local/bin wasn't on the PATH before the wizard
// installed Takt for the whole machine, which puts takt in /usr/local/bin.
// It says so after the wizard, and only when no takt is on the PATH.
func TestInstallScriptPathNoteComesLastAndOnlyWhenNeeded(t *testing.T) {
	arch := scriptArch(t)
	for _, whole := range []bool{true, false} {
		dir := t.TempDir()
		rel := filepath.Join(dir, "rel")
		sysBin := filepath.Join(dir, "usr-local-bin")
		for _, d := range []string{rel, sysBin} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// The wizard: a whole-machine install links takt into sysBin.
		wizard := "#!/bin/sh\n[ \"$1\" = version ] && { echo 9.9.9; exit 0; }\necho \"wizard: $*\"\n"
		if whole {
			wizard += "ln -s \"$0\" " + filepath.Join(sysBin, "takt") + "\n"
		}
		archive := "takt_9.9.9_" + runtime.GOOS + "_" + arch + ".tar.gz"
		tarGzBody(t, filepath.Join(rel, archive), wizard)
		if err := os.WriteFile(filepath.Join(rel, "checksums.txt"), []byte(sha256File(t, filepath.Join(rel, archive))+"  "+archive+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		installDir := filepath.Join(dir, "home", ".local", "bin")
		env := []string{"TAKT_VERSION=9.9.9", "TAKT_RELEASE_URL=file://" + rel, "TAKT_INSTALL_DIR=" + installDir, "HOME=" + filepath.Join(dir, "home"),
			"PATH=" + sysBin + string(os.PathListSeparator) + "/usr/bin:/bin"}
		out, ok := installScript(t, env, "--yes")
		if !ok {
			t.Fatalf("whole=%v: failed\n%s", whole, out)
		}
		note := strings.Index(out, "is not on your PATH")
		switch {
		case whole && note >= 0:
			t.Errorf("a whole-machine install, takt on the PATH, got the note:\n%s", out)
		case !whole && (note < 0 || note < strings.Index(out, "wizard:")):
			t.Errorf("takt not on the PATH: the note should come after the wizard:\n%s", out)
		}
	}
}

// A release that can't be downloaded stops install.sh with a non-zero exit
// and a line of Takt's, with nothing installed.
func TestInstallScriptFailedDownload(t *testing.T) {
	scriptArch(t)
	dir := t.TempDir()
	installDir := filepath.Join(dir, "bin")
	out, ok := installScript(t, []string{"TAKT_VERSION=9.9.9", "TAKT_RELEASE_URL=file://" + filepath.Join(dir, "nothing-here"), "TAKT_INSTALL_DIR=" + installDir, "HOME=" + dir}, "--no-wizard")
	if ok || !strings.Contains(out, "takt install: couldn't download") || !strings.Contains(out, "nothing was installed") {
		t.Errorf("ok=%v\n%s", ok, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "takt")); err == nil {
		t.Error("installed without a download")
	}
}

// A version with no release (404) isn't fixed by trying again in a moment:
// install.sh says it isn't published, and how to get one that is.
func TestInstallScriptUnpublishedVersion(t *testing.T) {
	scriptArch(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	dir := t.TempDir()
	installDir := filepath.Join(dir, "bin")
	out, ok := installScript(t, []string{"TAKT_VERSION=9.9.9", "TAKT_RELEASE_URL=" + srv.URL, "TAKT_INSTALL_DIR=" + installDir, "HOME=" + dir}, "--no-wizard")
	if ok || !strings.Contains(out, "takt install: takt 9.9.9 isn't published for ") || !strings.Contains(out, "Leave out TAKT_VERSION") || strings.Contains(out, "Try again") {
		t.Errorf("ok=%v\n%s", ok, out)
	}
}

// curl -fsSL https://takt.now/install | sh can't see curl fail: install.sh
// runs nothing until its last line, so a download cut short anywhere
// before it runs no command.
func TestInstallScriptCutShortRunsNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh runs in a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	end := strings.LastIndex(script, "\nmain \"$@\"\n")
	if end < 0 || !strings.HasSuffix(script, "\nmain \"$@\"\n") {
		t.Fatal("install.sh doesn't end by calling main")
	}
	fake := t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	for _, name := range []string{"uname", "curl", "mkdir", "mktemp", "rm", "chmod", "cp", "mv", "tar", "sed", "awk", "sha256sum", "shasum", "cygpath", "powershell.exe"} {
		if err := os.WriteFile(filepath.Join(fake, name), []byte("#!"+sh+"\necho "+name+" >>"+log+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for cut := 0; cut <= end; cut += 23 {
		cmd := exec.Command(sh, "-c", script[:cut], "install", "--no-wizard")
		cmd.Env = []string{"PATH=" + fake, "HOME=" + t.TempDir()}
		stdout, _ := cmd.Output()
		if ran, _ := os.ReadFile(log); len(ran) > 0 || len(stdout) > 0 {
			t.Fatalf("cut at %d of %d, it ran %q and printed %q; the end:\n%s", cut, len(script), ran, stdout, script[max(0, cut-120):cut])
		}
	}
}

// install.ps1 downloads without PowerShell's progress bar, which made a
// 17 MB download take over a minute, and puts it back for the session.
func TestInstallPS1DownloadsQuietly(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	quiet := strings.Index(s, "$ProgressPreference = 'SilentlyContinue'")
	restore := strings.Index(s, "finally { $ProgressPreference = $SavedProgress }")
	for _, dl := range []string{`Invoke-WebRequest -UseBasicParsing -Uri "${BaseUrl}/${Archive}"`, `Invoke-WebRequest -UseBasicParsing -Uri "${BaseUrl}/checksums.txt"`} {
		i := strings.Index(s, dl)
		if quiet < 0 || i < quiet || restore < i {
			t.Errorf("%s isn't between the quiet progress and its restore", dl)
		}
	}
	if strings.Count(s, "Invoke-WebRequest") != 2 {
		t.Errorf("a download outside the quiet block: %d", strings.Count(s, "Invoke-WebRequest"))
	}
}

// install.ps1 checks the same, where PowerShell is there to run it.
func TestInstallPS1Checksums(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		if pwsh, err = exec.LookPath("powershell"); err != nil {
			t.Skip("no PowerShell")
		}
	}
	dir := t.TempDir()
	for _, arch := range []string{"amd64", "arm64"} {
		f, err := os.Create(filepath.Join(dir, "takt_9.9.9_windows_"+arch+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		w, _ := zw.Create("takt.exe")
		_, _ = w.Write([]byte("not really"))
		_ = zw.Close()
		_ = f.Close()
	}
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(strings.Repeat("ab", 32)+"  takt_9.9.9_windows_amd64.zip\n"+strings.Repeat("ab", 32)+"  takt_9.9.9_windows_arm64.zip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(pwsh, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", filepath.Join("..", "..", "install.ps1"))
	cmd.Env = append(os.Environ(), "TAKT_VERSION=9.9.9", "TAKT_FROM_DIR="+dir, "TAKT_INSTALL_DIR="+filepath.Join(dir, "bin"), "TAKT_DRY_RUN=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "doesn't match the release's checksum") {
		t.Errorf("err=%v\n%s", err, out)
	}
}
