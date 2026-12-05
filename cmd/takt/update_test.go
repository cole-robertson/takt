package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// Run again over an install, install.sh tells the wizard which version it
// replaced, so it can say what it updated from.
func TestInstallScriptPassesTheOldVersion(t *testing.T) {
	arch := scriptArch(t)
	dir := t.TempDir()
	from := filepath.Join(dir, "dist")
	installDir := filepath.Join(dir, "bin")
	for _, d := range []string{from, installDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(installDir, "takt"), []byte(fakeTakt("0.1.0")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, "takt-"+runtime.GOOS+"-"+arch), []byte(fakeTakt("0.1.1")), 0o644); err != nil {
		t.Fatal(err)
	}
	out, ok := installScript(t, []string{"TAKT_VERSION=0.1.1", "TAKT_FROM_DIR=" + from, "TAKT_INSTALL_DIR=" + installDir, "HOME=" + dir}, "--yes")
	if !ok || !strings.Contains(out, "wizard: install-wizard --yes --from 0.1.0") {
		t.Errorf("ok=%v\n%s", ok, out)
	}
}

// Takt set up for the whole machine links /usr/local/bin/takt to its own
// copy, and the wizard's update reads the version there: the installer
// replaced the link with the new build, so the update saw nothing to do
// and the services kept the old one. The link stays, and the wizard runs
// from the download, with no terminal or answer needed.
func TestInstallScriptKeepsAWholeMachineLink(t *testing.T) {
	arch := scriptArch(t)
	dir := t.TempDir()
	from, installDir, lib := filepath.Join(dir, "dist"), filepath.Join(dir, "bin"), filepath.Join(dir, "lib")
	for _, d := range []string{from, installDir, lib} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(lib, "takt"), []byte(fakeTakt("0.1.0")), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(installDir, "takt")
	if err := os.Symlink(filepath.Join(lib, "takt"), link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, "takt-"+runtime.GOOS+"-"+arch), []byte(fakeTakt("0.1.1")), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"TAKT_VERSION=0.1.1", "TAKT_FROM_DIR=" + from, "TAKT_INSTALL_DIR=" + installDir, "HOME=" + dir}
	out, ok := installScript(t, env)
	if !ok || !strings.Contains(out, "wizard: install-wizard --from 0.1.0") {
		t.Errorf("ok=%v\n%s", ok, out)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v", err)
	}
	if out, ok := installScript(t, env, "--no-wizard"); ok || !strings.Contains(out, "nothing was updated") {
		t.Errorf("--no-wizard: ok=%v\n%s", ok, out)
	}
}

// What an update says: what it restarts and what becomes of the jobs
// running here, then what it updated.
func TestUpdateSays(t *testing.T) {
	both := installed{coordinator: true, worker: true, name: "build-box"}
	if got, want := updated("0.1.0", "0.1.1", both, ""), "Updated Takt 0.1.0 → 0.1.1 on build-box. Workers on other machines follow within a minute."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := restarting("0.1.0", "0.1.1", both), "Updating Takt 0.1.0 → 0.1.1 on build-box. This restarts its coordinator and worker: jobs running here keep running and reconnect, and any still away after two minutes go back to the queue and run elsewhere."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	w := installed{worker: true, name: "laptop"}
	if got, want := updated("", "0.1.1", w, ""), "Updated Takt to 0.1.1 on laptop."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// A worker runs its coordinator's build: updated alone, it goes back.
	if got := updated("0.1.0", "0.1.1", w, "0.1.0"); !strings.Contains(got, "Its worker runs its coordinator's version, 0.1.0, again within a minute: run the installer on the coordinator") {
		t.Errorf("got %q", got)
	}
	if got := restarting("0.1.0", "0.1.1", w); !strings.Contains(got, "This restarts its worker:") {
		t.Errorf("got %q", got)
	}
}

// joinedWorker writes a joined worker's config at path, for a coordinator
// that isn't there.
func joinedWorker(t *testing.T, path, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`{"url": "https://127.0.0.1:9", "token": "t", "pin": "sha256//x", "name": %q}`, name)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The installer run again over a per-user install restarts its services,
// which run the program it replaced, and says so.
func TestPerUserUpdateRestartsItsServices(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("per-user services restart through systemd or launchd")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	state := filepath.Join(home, "state")
	t.Setenv("TAKT_STATE_DIR", state)
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	joinedWorker(t, filepath.Join(cfgDir, "takt", "worker.json"), "build-box")
	var calls []string
	old := serviceCommand
	serviceCommand = func(name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil
	}
	t.Cleanup(func() { serviceCommand = old })

	in, ok := findInstalled(state)
	if !ok || in.system || in.coordinator || !in.worker || in.name != "build-box" {
		t.Fatalf("found %+v, %v", in, ok)
	}
	var out bytes.Buffer
	(&wizard{out: &out}).update(in, "0.1.0")
	want := "systemctl --user restart takt-worker.service"
	if runtime.GOOS == "darwin" {
		want = fmt.Sprintf("launchctl kickstart -k gui/%d/now.takt.worker", os.Getuid())
	}
	if len(calls) != 1 || calls[0] != want {
		t.Errorf("ran %q, want %q", calls, want)
	}
	for _, s := range []string{
		"Updating Takt 0.1.0 → " + model.BuildVersion + " on build-box. This restarts its worker:",
		"Updated Takt 0.1.0 → " + model.BuildVersion + " on build-box.",
	} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("no %q in: %s", s, out.String())
		}
	}

	// Run again with this build installed already: nothing restarts.
	calls, out = nil, bytes.Buffer{}
	(&wizard{out: &out}).update(in, model.BuildVersion)
	if len(calls) != 0 || !strings.Contains(out.String(), "nothing to update") {
		t.Errorf("ran %q; said: %s", calls, out.String())
	}
}

// A whole-machine install is found by its marker, with its worker's config
// in its state.
func TestFindsTheSystemInstall(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	marker := filepath.Join(dir, "system.json")
	if err := os.WriteFile(marker, []byte(fmt.Sprintf(`{"account": "takt", "home": %q, "state": %q, "cache": %q, "bin": %q}`, dir, state, filepath.Join(dir, "cache"), filepath.Join(dir, "bin"))), 0o644); err != nil {
		t.Fatal(err)
	}
	joinedWorker(t, filepath.Join(state, "worker.json"), "build-box")
	t.Setenv("TAKT_SYSTEM_MARKER", marker)
	paths.ReloadSystem()
	t.Cleanup(paths.IgnoreSystemInstall)
	in, ok := findInstalled(state)
	if !ok || !in.system || !in.worker || in.name != "build-box" {
		t.Errorf("found %+v, %v", in, ok)
	}
}
