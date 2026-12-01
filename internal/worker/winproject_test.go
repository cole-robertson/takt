//go:build !windows

package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testBase(dir string, built time.Time) winImage {
	return winImage{Format: winImageFormat, BuiltAt: built, Dir: dir}
}

// The key is the setup, the env and the base image: change any and the
// project gets a new image; how the script's lines end doesn't count.
func TestWinProjectKey(t *testing.T) {
	built := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	base := testBase("/a", built)
	setup := "winget install ruby\ngem install bundler"
	k := winProjectKey(setup, []string{"A=1", "B=2"}, base)
	if len(k) != 16 {
		t.Fatalf("%q", k)
	}
	same := []string{
		winProjectKey("winget install ruby  \r\ngem install bundler\r\n", []string{"A=1", "B=2"}, base),
		winProjectKey(setup, []string{"B=2", "A=1"}, base),
		winProjectKey(setup, []string{"A=1", "B=2"}, testBase("/elsewhere", built.Local())), // a pulled copy, another dir
	}
	for i, s := range same {
		if s != k {
			t.Errorf("same %d: %s != %s", i, s, k)
		}
	}
	other := []string{
		winProjectKey(setup+"\ngem install rake", []string{"A=1", "B=2"}, base),
		winProjectKey(setup, []string{"A=1", "B=3"}, base),
		winProjectKey(setup, nil, base),
		winProjectKey(setup, []string{"A=1", "B=2"}, testBase("/a", built.Add(time.Hour))),
	}
	seen := map[string]bool{k: true}
	for i, s := range other {
		if seen[s] {
			t.Errorf("other %d collides: %s", i, s)
		}
		seen[s] = true
	}
}

func TestSplitSetupSteps(t *testing.T) {
	script := `# Ruby, as on GitHub's runners
winget install --id RubyInstallerTeam.RubyWithDevKit.3.4 -e --silent

gem install bundler
if (-not (Test-Path C:\vcpkg)) {
  git clone https://github.com/microsoft/vcpkg C:\vcpkg  # {not a brace}
  C:\vcpkg\bootstrap-vcpkg.bat
}
C:\vcpkg\vcpkg install ` + "`" + `
  glew:x64-windows-static
Get-ChildItem C:\ |
  Select-Object Name
$s = @"
{ not code
"@
Write-Output "a ) quoted paren"`
	want := []string{
		"winget install --id RubyInstallerTeam.RubyWithDevKit.3.4 -e --silent",
		"gem install bundler",
		"if (-not (Test-Path C:\\vcpkg)) {\n  git clone https://github.com/microsoft/vcpkg C:\\vcpkg  # {not a brace}\n  C:\\vcpkg\\bootstrap-vcpkg.bat\n}",
		"C:\\vcpkg\\vcpkg install `\n  glew:x64-windows-static",
		"Get-ChildItem C:\\ |\n  Select-Object Name",
		"$s = @\"\n{ not code\n\"@",
		"Write-Output \"a ) quoted paren\"",
	}
	if got := splitSetupSteps(script); !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	if got := splitSetupSteps(""); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestWinSetupScript(t *testing.T) {
	s := winSetupScript([]string{"winget install ruby", "gem install bundler"}, []string{`VCPKG_INSTALLATION_ROOT=C:\vcpkg`})
	for _, want := range []string{
		"$ErrorActionPreference = 'Stop'",
		"Add-AppxPackage -RegisterByFamilyName -MainPackage Microsoft.DesktopAppInstaller_8wekyb3d8bbwe",
		`[Environment]::SetEnvironmentVariable('VCPKG_INSTALLATION_ROOT', 'C:\vcpkg', 'Machine')`,
		`$env:VCPKG_INSTALLATION_ROOT = 'C:\vcpkg'`,
		"Write-Output '##takt-setup-step 1'\n$global:LASTEXITCODE = 0\nwinget install ruby\nif ($LASTEXITCODE) { exit $LASTEXITCODE }\nUpdate-TaktPath\n",
		"Write-Output '##takt-setup-step 2'\n$global:LASTEXITCODE = 0\ngem install bundler\n",
		"[Environment]::GetEnvironmentVariable('Path', 'Machine')",
		"Add-AppxPackage -Path $src", // winget's source index, which searches need
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	// The env is set before the first step, which may use it.
	if strings.Index(s, "SetEnvironmentVariable('VCPKG") > strings.Index(s, "##takt-setup-step 1") {
		t.Error("env after the first step")
	}
}

func TestSetupProgress(t *testing.T) {
	var out bytes.Buffer
	p := newSetupProgress(&out, "building chalk's Windows image for ruby_llm", []string{"winget install ruby", "gem install bundler\nmore"}, 0)
	_, _ = p.Write([]byte("##takt-setup-step 1\r\nFound Ruby\r\n##takt-se"))
	_, _ = p.Write([]byte("tup-step 2\r\nERROR: no network"))
	step, tail := p.done()
	if step != 2 || tail != "Found Ruby\nERROR: no network" {
		t.Fatalf("step %d tail %q", step, tail)
	}
	for _, want := range []string{
		"takt: building chalk's Windows image for ruby_llm (setup step 1 of 2): winget install ruby\n",
		"Found Ruby\r\n",
		"takt: building chalk's Windows image for ruby_llm (setup step 2 of 2): gem install bundler\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "##takt") {
		t.Errorf("a marker got through:\n%s", out.String())
	}
}

// fakeSetupVM plays a setup VM: it prints the markers of the steps it gets
// through, then fails with code at step failAt (0: passes).
type fakeSetupVM struct {
	overlay  string
	failAt   int
	code     int
	runErr   error
	finished bool
	closed   bool
	script   string
}

func (f *fakeSetupVM) Run(ctx context.Context, script string, out io.Writer) (int, error) {
	f.script = script
	if f.runErr != nil {
		return 1, f.runErr
	}
	for i := 1; strings.Contains(script, fmt.Sprintf("%s%d'", winSetupMarker, i)); i++ {
		fmt.Fprintf(out, "%s%d\r\nstep %d output\r\n", winSetupMarker, i, i)
		if i == f.failAt {
			fmt.Fprintf(out, "boom at %d\r\n", i)
			return f.code, nil
		}
	}
	return 0, nil
}
func (f *fakeSetupVM) Finish(context.Context) error { f.finished = true; return nil }
func (f *fakeSetupVM) Close()                       { f.closed = true }

type projectHarness struct {
	root   string
	boots  []*fakeSetupVM
	next   func() *fakeSetupVM
	reply  WinLeaseReply
	pulled int
	pullOK bool
	shared []string
}

func newProjectHarness(t *testing.T) *projectHarness {
	h := &projectHarness{root: t.TempDir(), reply: WinLeaseReply{Action: "build"}, next: func() *fakeSetupVM { return &fakeSetupVM{} }}
	oldBoot, oldAsk, oldPull, oldShare, oldFree := bootSetupVM, askProjectImage, pullProjectImage, shareProjectImage, projectFreeGB
	t.Cleanup(func() {
		bootSetupVM, askProjectImage, pullProjectImage, shareProjectImage, projectFreeGB = oldBoot, oldAsk, oldPull, oldShare, oldFree
	})
	projectFreeGB = func(string) int { return 500 }
	bootSetupVM = func(ctx context.Context, base winImage, name, dir, overlay string, cores, memMB int) (winSetupVM, error) {
		if !strings.HasPrefix(name, winSetupPrefix) || cores < 2 || memMB < 4096 {
			t.Errorf("boot %s %d cores %d MB", name, cores, memMB)
		}
		vm := h.next()
		vm.overlay = overlay
		if err := os.WriteFile(overlay, []byte("qcow2"), 0o644); err != nil {
			t.Fatal(err)
		}
		h.boots = append(h.boots, vm)
		return vm, nil
	}
	askProjectImage = func(key, project string) (WinLeaseReply, error) { return h.reply, nil }
	pullProjectImage = func(ctx context.Context, reply WinLeaseReply, base winImage, pdir, key, project string) error {
		h.pulled++
		if !h.pullOK {
			return errors.New("registry gone")
		}
		return os.WriteFile(filepath.Join(pdir, "disk.qcow2"), []byte("pulled"), 0o644)
	}
	shareProjectImage = func(root, key string) error { h.shared = append(h.shared, key); return nil }
	return h
}

// The first job of a project on a host builds its image and waits for it;
// the next ones start from it at once. A setup that fails fails the job
// with its log, and isn't run again for the same setup and base.
func TestWinProjectImageBuildsOnceAndRemembersFailures(t *testing.T) {
	h := newProjectHarness(t)
	h.reply.Share = true
	base := testBase(t.TempDir(), time.Now().Add(-24*time.Hour))
	spec := winProjectSpec{Project: "ruby_llm", Host: "chalk", Setup: "winget install ruby\ngem install bundler", Env: []string{"A=1"}, Cores: 2, MemMB: 4096}
	ctx := context.Background()

	var log bytes.Buffer
	img, sec, err := ensureWinProjectImage(ctx, h.root, base, spec, &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	key := winProjectKey(spec.Setup, spec.Env, base)
	pdir := filepath.Join(h.root, "projects", key)
	if len(h.boots) != 1 || !h.boots[0].finished || !h.boots[0].closed || img.Disk != filepath.Join(pdir, "disk.qcow2") || img.Dir != base.Dir || sec <= 0 {
		t.Fatalf("boots %d img %+v sec %v", len(h.boots), img, sec)
	}
	if _, err := os.Stat(img.Disk); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "building chalk's Windows image for ruby_llm (setup step 2 of 2): gem install bundler") {
		t.Fatalf("log:\n%s", log.String())
	}
	if !reflect.DeepEqual(h.shared, []string{key}) {
		t.Fatalf("shared %v", h.shared)
	}

	// Again: no VM, at once.
	log.Reset()
	img2, sec, err := ensureWinProjectImage(ctx, h.root, base, spec, &log)
	if err != nil || len(h.boots) != 1 || img2.Disk != img.Disk || sec != 0 || !strings.Contains(log.String(), "using chalk's Windows image for ruby_llm") {
		t.Fatalf("reuse: %v boots %d sec %v\n%s", err, len(h.boots), sec, log.String())
	}

	// Another setup: another image; this one fails at its second step.
	bad := spec
	bad.Setup = "winget install ruby\nexit 5\ngem install rake"
	h.next = func() *fakeSetupVM { return &fakeSetupVM{failAt: 2, code: 5} }
	log.Reset()
	_, _, err = ensureWinProjectImage(ctx, h.root, base, bad, &log)
	var se *WinSetupError
	if !errors.As(err, &se) || se.Cached || se.Step != 2 || se.Steps != 3 || se.Code != 5 || se.What != "exit 5" || len(h.boots) != 2 {
		t.Fatalf("%#v boots %d\n%s", err, len(h.boots), log.String())
	}
	if err.Error() != "the Windows setup of ruby_llm failed at step 2 of 3 (exit 5)" {
		t.Fatalf("%q", err)
	}
	badDir := filepath.Join(h.root, "projects", winProjectKey(bad.Setup, bad.Env, base))
	if _, err := os.Stat(filepath.Join(badDir, "disk-building.qcow2")); !os.IsNotExist(err) {
		t.Fatal("a failed build left its disk")
	}
	// Not again: the job fails at once, with the setup's log.
	log.Reset()
	_, _, err = ensureWinProjectImage(ctx, h.root, base, bad, &log)
	if !errors.As(err, &se) || !se.Cached || len(h.boots) != 2 || !strings.Contains(log.String(), "boom at 2") {
		t.Fatalf("%v boots %d\n%s", err, len(h.boots), log.String())
	}
	// A new base image: the setup runs again.
	h.next = func() *fakeSetupVM { return &fakeSetupVM{} }
	newBase := testBase(base.Dir, base.BuiltAt.Add(time.Hour))
	if _, _, err := ensureWinProjectImage(ctx, h.root, newBase, bad, &log); err != nil || len(h.boots) != 3 {
		t.Fatalf("new base: %v boots %d", err, len(h.boots))
	}
	// The VM itself failing isn't the setup's: no verdict, the next job tries again.
	flaky := spec
	flaky.Setup = "winget install python"
	h.next = func() *fakeSetupVM { return &fakeSetupVM{runErr: errors.New("connection lost")} }
	if _, _, err := ensureWinProjectImage(ctx, h.root, base, flaky, &log); err == nil || errors.As(err, &se) {
		t.Fatalf("%v", err)
	}
	h.next = func() *fakeSetupVM { return &fakeSetupVM{} }
	if _, _, err := ensureWinProjectImage(ctx, h.root, base, flaky, &log); err != nil || len(h.boots) != 5 {
		t.Fatalf("%v boots %d", err, len(h.boots))
	}
	// The env reaches the VM's script.
	if !strings.Contains(h.boots[0].script, "$env:A = '1'") {
		t.Fatalf("script:\n%s", h.boots[0].script)
	}
}

// The image is keyed by what it holds, not by the project: two worktrees of
// one repository (folders "spotifast" and "spotifast-egui037"), or two
// repositories with the same setup, share one image and one build.
func TestWinProjectImageIsSharedAcrossWorktrees(t *testing.T) {
	h := newProjectHarness(t)
	base := testBase(t.TempDir(), time.Now())
	setup := "winget install --id Microsoft.VisualStudio.2022.BuildTools -e --silent"
	env := []string{`VCPKG_INSTALLATION_ROOT=C:\vcpkg`}
	var log bytes.Buffer
	a, _, err := ensureWinProjectImage(context.Background(), h.root, base, winProjectSpec{Project: "spotifast", Host: "flow", Setup: setup, Env: env, Cores: 2, MemMB: 4096}, &log)
	if err != nil {
		t.Fatal(err)
	}
	b, sec, err := ensureWinProjectImage(context.Background(), h.root, base, winProjectSpec{Project: "spotifast-egui037", Host: "flow", Setup: setup, Env: env, Cores: 2, MemMB: 4096}, &log)
	if err != nil || len(h.boots) != 1 || a.Disk != b.Disk || sec != 0 {
		t.Fatalf("%v boots %d %s %s", err, len(h.boots), a.Disk, b.Disk)
	}
}

// A remembered failure is the image's: any change to what the setup VM
// runs (Takt's own pre-setup included) runs the setup again, and so do a
// day passing and a fresh run (--no-cache).
func TestWinSetupFailureIsForgotten(t *testing.T) {
	h := newProjectHarness(t)
	base := testBase(t.TempDir(), time.Now())
	spec := winProjectSpec{Project: "spotifast", Host: "flow", Setup: "winget install vs", Cores: 2, MemMB: 4096}
	h.next = func() *fakeSetupVM { return &fakeSetupVM{failAt: 1, code: 7} }
	var log bytes.Buffer
	ctx := context.Background()
	if _, _, err := ensureWinProjectImage(ctx, h.root, base, spec, &log); err == nil {
		t.Fatal("the setup passed")
	}
	var se *WinSetupError
	if _, _, err := ensureWinProjectImage(ctx, h.root, base, spec, &log); !errors.As(err, &se) || !se.Cached || len(h.boots) != 1 {
		t.Fatalf("not replayed: %v boots %d", err, len(h.boots))
	}
	// Takt's pre-setup changes, nothing else: the setup runs again.
	old := winPreSetup
	t.Cleanup(func() { winPreSetup = old })
	winPreSetup = old + "winget source reset --force\n"
	h.next = func() *fakeSetupVM { return &fakeSetupVM{failAt: 1, code: 7} }
	if _, _, err := ensureWinProjectImage(ctx, h.root, base, spec, &log); !errors.As(err, &se) || se.Cached || len(h.boots) != 2 {
		t.Fatalf("replayed after the pre-setup changed: %v boots %d", err, len(h.boots))
	}
	// A fresh run forgets the failure.
	h.next = func() *fakeSetupVM { return &fakeSetupVM{} }
	fresh := spec
	fresh.Fresh = true
	if _, _, err := ensureWinProjectImage(ctx, h.root, base, fresh, &log); err != nil || len(h.boots) != 3 {
		t.Fatalf("fresh: %v boots %d", err, len(h.boots))
	}
	// A day old, it is forgotten too.
	pdir := t.TempDir()
	_ = writeJSONFile(filepath.Join(pdir, "failed.json"), winSetupFailure{At: time.Now().Add(-25 * time.Hour)})
	if rememberedFailure(pdir, false, time.Now()) != nil {
		t.Fatal("a failure from yesterday replayed")
	}
	_ = writeJSONFile(filepath.Join(pdir, "failed.json"), winSetupFailure{At: time.Now().Add(-time.Hour)})
	if rememberedFailure(pdir, false, time.Now()) == nil {
		t.Fatal("a failure from an hour ago forgotten")
	}
}

// Another host shared the image: this one pulls it and builds nothing,
// unless the pull fails.
func TestWinProjectImagePulls(t *testing.T) {
	h := newProjectHarness(t)
	h.reply = WinLeaseReply{Action: "pull", Tag: "k-amd64"}
	h.pullOK = true
	base := testBase(t.TempDir(), time.Now())
	spec := winProjectSpec{Project: "spotifast", Host: "flow", Setup: "winget install vs", Cores: 2, MemMB: 4096}
	var log bytes.Buffer
	img, _, err := ensureWinProjectImage(context.Background(), h.root, base, spec, &log)
	if err != nil || h.pulled != 1 || len(h.boots) != 0 {
		t.Fatalf("%v pulled %d boots %d\n%s", err, h.pulled, len(h.boots), log.String())
	}
	p := readWinProjectImage(filepath.Dir(img.Disk), base)
	if p == nil || !p.Pulled {
		t.Fatalf("%+v", p)
	}
	spec.Setup = "winget install vs --override x"
	h.pullOK = false
	if _, _, err := ensureWinProjectImage(context.Background(), h.root, base, spec, &log); err != nil || h.pulled != 2 || len(h.boots) != 1 {
		t.Fatalf("%v pulled %d boots %d", err, h.pulled, len(h.boots))
	}
	if len(h.shared) != 0 {
		t.Fatal("shared without the coordinator asking")
	}
}

// Old project images go by the disk policy: when their base image is
// replaced, when Windows VMs are off, or after a month unused.
func TestWindowsProjectItems(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	cur := testBase(filepath.Join(dir, "images", "cur"), now.Add(-48*time.Hour))
	old := testBase(filepath.Join(dir, "images", "old"), now.Add(-30*24*time.Hour))
	mk := func(key string, base winImage, built time.Time, failed bool) {
		pdir := filepath.Join(dir, "projects", key)
		_ = os.MkdirAll(pdir, 0o755)
		if failed {
			_ = writeJSONFile(filepath.Join(pdir, "failed.json"), winSetupFailure{Key: key, Project: "p", Base: winBaseVersion(base), At: built})
			return
		}
		_ = os.WriteFile(filepath.Join(pdir, "disk.qcow2"), []byte("x"), 0o644)
		_ = writeJSONFile(filepath.Join(pdir, "project.json"), winProjectImage{Key: key, Project: "p", Base: winBaseVersion(base), BuiltAt: built})
	}
	mk("fresh", cur, now.Add(-time.Hour), false)
	mk("oldbase", old, now.Add(-time.Hour), false)
	mk("unused", cur, now.Add(-40*24*time.Hour), false)
	mk("failed", cur, now.Add(-time.Hour), true)
	_ = os.MkdirAll(filepath.Join(dir, "projects", "half"), 0o755) // an interrupted build
	mk("usedtoday", cur, now.Add(-40*24*time.Hour), false)
	markUsed(filepath.Join(dir, "projects", "usedtoday", "last-used"))

	e := &tidyEnv{now: now, root: t.TempDir()}
	expired := func(w winTidy) map[string]bool {
		got := map[string]bool{}
		for _, it := range windowsProjectItems(e, w) {
			f := strings.Fields(it.what)
			got[strings.Trim(f[len(f)-1], "()")] = it.expired
		}
		return got
	}
	want := map[string]bool{"fresh": false, "oldbase": true, "unused": true, "failed": false, "half": true, "usedtoday": false}
	w := winTidy{dir: dir, wanted: true, current: &cur}
	if got := expired(w); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	w.wanted = false
	for k, v := range expired(w) {
		if !v {
			t.Errorf("%s kept with Windows VMs off", k)
		}
	}
	w.busy = true
	if len(windowsProjectItems(e, w)) != 0 {
		t.Error("tidied while a VM runs")
	}
}
