package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeRunner answers commands from a table and records what ran.
type fakeRunner struct {
	has     map[string]bool
	answers map[string]string // "name args..." -> stdout; missing means it fails
	ran     []string
}

func (f *fakeRunner) Output(_ context.Context, env []string, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.ran = append(f.ran, line)
	if out, ok := f.answers[line]; ok {
		return out, nil
	}
	return "", errors.New("exit status 1")
}

func (f *fakeRunner) Has(name string) bool { return f.has[name] }

var (
	aptOwner    = Owner{Manager: Apt, Package: "takt", Path: "/usr/bin/takt"}
	dnfOwner    = Owner{Manager: Dnf, Package: "takt", Path: "/usr/bin/takt"}
	pacmanOwner = Owner{Manager: Pacman, Package: "takt", Path: "/usr/bin/takt"}
	aurOwner    = Owner{Manager: Pacman, Package: "takt-bin", Path: "/usr/bin/takt"}
	brewOwner   = Owner{Manager: Homebrew, Package: "takt", Path: "/opt/homebrew/Cellar/takt/0.1.0/bin/takt"}
	noOwner     = Owner{Path: "/home/me/.local/bin/takt"}
)

// The update decision table: who owns the program, and what this worker
// may run, decide how it follows the coordinator.
func TestDecideTable(t *testing.T) {
	cases := []struct {
		name   string
		f      Facts
		action Action
		steps  [][]string
		detail string // a part of Detail
		fix    string
	}{
		{name: "same build", f: Facts{Current: "0.1.0", Want: "0.1.0", Owner: aptOwner}, action: Stay},
		{name: "a development build never updates", f: Facts{Current: "dev", Want: "0.2.0", Owner: noOwner}, action: Stay},

		// A package manager owns it.
		{name: "Nix never changes a store path", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: Owner{Manager: Nix, Package: "takt", Path: "/nix/store/x-takt-0.1.0/bin/takt"}, CanRun: true, Helper: true}, action: Blocked,
			detail: "Nix owns /nix/store/x-takt-0.1.0/bin/takt", fix: "nix flake update takt, then rebuild this machine's configuration (nixos-rebuild switch, darwin-rebuild switch, or nix profile upgrade takt)"},
		{name: "apt as root asks apt first", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: aptOwner, CanRun: true}, action: Query},
		{name: "apt offers the version", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: aptOwner, CanRun: true, Asked: true, Offered: []string{"0.2.0", "0.1.0"}}, action: Install,
			steps: [][]string{{"apt-get", "install", "-y", "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold", "takt=0.2.0"}}},
		{name: "apt hasn't it yet", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: aptOwner, CanRun: true, Asked: true, Offered: []string{"0.1.0"}}, action: Blocked,
			detail: "apt doesn't offer takt 0.2.0 yet (it offers 0.1.0)"},
		{name: "dnf upgrades to the exact version", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: dnfOwner, CanRun: true, Asked: true, Offered: []string{"0.2.0-1", "0.1.0-1"}}, action: Install,
			steps: [][]string{{"dnf", "install", "-y", "takt-0.2.0-1"}}},
		{name: "pacman installs when its repository has it", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: pacmanOwner, CanRun: true, Asked: true, Offered: []string{"0.2.0-1"}}, action: Install,
			steps: [][]string{{"pacman", "-S", "--noconfirm", "takt"}}},
		{name: "pacman's repository is behind", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: pacmanOwner, CanRun: true, Asked: true, Offered: []string{"0.1.0-1"}}, action: Blocked,
			detail: "pacman doesn't offer takt 0.2.0 yet (it offers 0.1.0-1)"},
		{name: "the AUR's takt-bin is the AUR helper's", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: aurOwner, CanRun: true}, action: Blocked,
			detail: "takt-bin from the AUR owns /usr/bin/takt, and Takt never writes over a package's files"},
		{name: "a whole-machine worker asks root", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: aptOwner, Helper: true}, action: Ask},
		{name: "a per-user worker can't run apt", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: aptOwner}, action: Blocked,
			detail: "apt owns /usr/bin/takt, and this worker can't run apt", fix: "sudo apt-get update && sudo apt-get install takt=0.2.0"},
		{name: "a per-user worker can't run dnf", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: dnfOwner}, action: Blocked,
			fix: "sudo dnf install takt-0.2.0"},
		{name: "no development build from a package repository", f: Facts{Current: "0.1.0", Want: "0.1.0+abc", Owner: aptOwner, Helper: true}, action: Blocked,
			detail: "the coordinator runs the development build 0.1.0+abc, which no package repository has"},
		// A pre-release comes from the beta repository, where a machine has it.
		{name: "a pre-release asks the package manager", f: Facts{Current: "0.1.0", Want: "0.2.0-rc.1", Owner: aptOwner, CanRun: true}, action: Query},
		{name: "apt offers a pre-release from the beta repository", f: Facts{Current: "0.1.0", Want: "0.2.0-rc.1", Owner: aptOwner, CanRun: true, Asked: true, Offered: []string{"0.2.0~rc.1", "0.1.0"}}, action: Install,
			steps: [][]string{{"apt-get", "install", "-y", "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold", "takt=0.2.0~rc.1"}}},
		{name: "pacman offers a pre-release from the beta repository", f: Facts{Current: "0.1.0", Want: "0.2.0-rc.1", Owner: pacmanOwner, CanRun: true, Asked: true, Offered: []string{"0.2.0rc.1-1"}}, action: Install,
			steps: [][]string{{"pacman", "-S", "--noconfirm", "takt"}}},
		{name: "no pre-release without the beta repository", f: Facts{Current: "0.1.0", Want: "0.2.0-rc.1", Owner: dnfOwner, CanRun: true, Asked: true, Offered: []string{"0.1.0-1"}}, action: Blocked,
			detail: "which only the beta repository has", fix: BetaInstall},
		{name: "no pre-release from Homebrew", f: Facts{Current: "0.1.0", Want: "0.2.0-rc.1", Owner: brewOwner, CanRun: true}, action: Blocked,
			detail: "pre-releases never go into the Homebrew tap"},
		{name: "Homebrew upgrades when it has the version", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: brewOwner, CanRun: true, Asked: true, Offered: []string{"0.2.0"}}, action: Install,
			steps: [][]string{{"brew", "upgrade", "takt"}}},
		{name: "Homebrew has another version", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: brewOwner, CanRun: true, Asked: true, Offered: []string{"0.3.0"}}, action: Blocked,
			detail: "Homebrew doesn't offer takt 0.2.0 yet"},

		// Nothing owns it: it replaces itself.
		{name: "a release, checked against its signature", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: noOwner, HasKey: true}, action: Replace},
		{name: "a release without a key to check it", f: Facts{Current: "0.1.0", Want: "0.2.0", Owner: noOwner}, action: Blocked,
			detail: "no key to check the signature of release 0.2.0"},
		{name: "no pre-release for a machine on a release", f: Facts{Current: "0.1.0", Want: "0.2.0-rc.1", Owner: noOwner, HasKey: true}, action: Blocked,
			detail: "doesn't move to a pre-release on its own"},
		{name: "a pre-release for a machine on one", f: Facts{Current: "0.2.0-rc.1", Want: "0.2.0-rc.2", Owner: noOwner, HasKey: true}, action: Replace},
		{name: "a development build from the coordinator", f: Facts{Current: "0.1.0+abc", Want: "0.1.0+def", Owner: noOwner}, action: Replace},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := Decide(c.f)
			if p.Action != c.action {
				t.Fatalf("action = %v, want %v (%+v)", p.Action, c.action, p)
			}
			if c.steps != nil && !reflect.DeepEqual(p.Steps, c.steps) {
				t.Errorf("steps = %q, want %q", p.Steps, c.steps)
			}
			if !strings.Contains(p.Detail, c.detail) {
				t.Errorf("detail = %q, want it to say %q", p.Detail, c.detail)
			}
			if c.fix != "" && p.Fix != c.fix {
				t.Errorf("fix = %q, want %q", p.Fix, c.fix)
			}
			if p.Action == Blocked && p.Detail == "" {
				t.Error("a blocked update must say why")
			}
			if c.action == Replace && p.Verified != IsRelease(c.f.Want) {
				t.Errorf("verified = %v for %s", p.Verified, c.f.Want)
			}
		})
	}
}

// A machine updated before its coordinator went back to the coordinator's
// version: apt and dnf installed it, and with pacman, which offers only the
// newest, the worker restarted every hour to ask for it.
func TestAMachineNeverGoesBack(t *testing.T) {
	owners := []Owner{noOwner, aptOwner, dnfOwner, zypperOwner, pacmanOwner, aurOwner, brewOwner, {Manager: Nix, Package: "takt", Path: "/nix/store/x/bin/takt"}}
	for _, o := range owners {
		for _, f := range []Facts{
			{HasKey: true},
			{Helper: true},
			{CanRun: true},
			{CanRun: true, Asked: true, Offered: []string{"0.2.0-1", "0.1.0-1", "0.1.0"}},
		} {
			f.Owner = o
			for _, v := range [][2]string{{"0.2.0", "0.1.0"}, {"0.2.0", "0.2.0-rc.1"}, {"0.2.0-rc.2", "0.2.0-rc.1"}, {"0.2.0-rc.1", "0.1.0"}, {"0.10.0", "0.9.0"}} {
				f.Current, f.Want = v[0], v[1]
				if p := Decide(f); p.Action != Stay || p.Detail != "" {
					t.Errorf("%s: %s with a coordinator on %s: %+v", o.Manager, f.Current, f.Want, p)
				}
			}
		}
	}
}

func TestTheCoordinatorsOwnWorkerFollowsTheNewestRelease(t *testing.T) {
	for _, c := range []struct {
		coordinator, newest string
		helper              bool
		want                string
	}{
		{"0.4.1", "0.4.2", true, "0.4.2"},
		{"0.4.1", "0.4.2", false, "0.4.1"}, // it would update alone, without the coordinator
		{"0.4.2", "0.4.1", true, "0.4.2"},
		{"0.4.1", "", true, "0.4.1"},
		{"0.4.1", "x; rm -rf /", true, "0.4.1"},
	} {
		if got := Wanted(c.coordinator, c.newest, c.helper); got != c.want {
			t.Errorf("coordinator %s, newest %q, root helper %v: %s, want %s", c.coordinator, c.newest, c.helper, got, c.want)
		}
	}
}

// Root's side of an update refuses too, whatever the worker asked for.
func TestApplyNeverInstallsAnOlderVersion(t *testing.T) {
	r := &fakeRunner{}
	res := Apply(context.Background(), aptOwner, "0.2.0", "0.1.0", r)
	if !res.OK || res.Detail != "takt 0.2.0 is installed already" || len(r.ran) != 0 {
		t.Fatalf("%+v, ran %q", res, r.ran)
	}
}

// A package manager's own files are never replaced: whatever the facts,
// a packaged program never gets Replace.
func TestPackagedProgramIsNeverReplaced(t *testing.T) {
	for _, o := range []Owner{aptOwner, dnfOwner, pacmanOwner, aurOwner, brewOwner} {
		for _, f := range []Facts{
			{Current: "0.1.0", Want: "0.2.0", Owner: o, HasKey: true},
			{Current: "0.1.0", Want: "0.2.0", Owner: o, HasKey: true, CanRun: true, Asked: true},
			{Current: "0.1.0+a", Want: "0.1.0+b", Owner: o, HasKey: true},
		} {
			if p := Decide(f); p.Action == Replace {
				t.Errorf("%s/%s: Replace for %+v", o.Manager, o.Package, f)
			}
		}
	}
}

func TestVersions(t *testing.T) {
	for pkg, want := range map[string]string{
		"0.2.0": "0.2.0", "0.2.0-1": "0.2.0", "1:0.2.0-1": "0.2.0", "0.2.0~rc.1": "0.2.0-rc.1", "0.2.0~rc.1-3": "0.2.0-rc.1",
		"0.2.0rc.1-1": "0.2.0-rc.1", "0.4.0beta.12-1": "0.4.0-beta.12", "0.4.0alpha.1": "0.4.0-alpha.1",
	} {
		if got := Upstream(pkg); got != want {
			t.Errorf("Upstream(%q) = %q, want %q", pkg, got, want)
		}
	}
	if got := PackageVersion("0.2.0-rc.1"); got != "0.2.0~rc.1" {
		t.Errorf("PackageVersion = %q", got)
	}
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"0.2.0", "0.1.9", 1}, {"0.2.0-rc.1", "0.2.0", -1}, {"0.2.0-rc.2", "0.2.0-rc.10", -1}, {"1.0.0", "1.0.0", 0},
	} {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	if !IsPrerelease("0.2.0-rc.1") || IsPrerelease("0.2.0") || IsRelease("0.1.0+abc") || IsRelease("0.1.0-dev") {
		t.Error("release and pre-release versions misread")
	}
}

func TestDetectAsksEachPackageDatabase(t *testing.T) {
	path := "/usr/bin/takt"
	cases := []struct {
		name string
		r    *fakeRunner
		want Owner
	}{
		{"dpkg", &fakeRunner{has: map[string]bool{"dpkg-query": true, "rpm": true}, answers: map[string]string{"dpkg-query -S " + path: "takt: /usr/bin/takt\n"}}, Owner{Apt, "takt", path}},
		{"rpm, with dpkg there too", &fakeRunner{has: map[string]bool{"dpkg-query": true, "rpm": true}, answers: map[string]string{"rpm -qf --queryformat %{NAME} " + path: "takt"}}, Owner{Dnf, "takt", path}},
		{"the AUR", &fakeRunner{has: map[string]bool{"pacman": true}, answers: map[string]string{"pacman -Qqo " + path: "takt-bin\n"}}, Owner{Pacman, "takt-bin", path}},
		{"nothing", &fakeRunner{has: map[string]bool{"pacman": true, "rpm": true}}, Owner{Path: path}},
	}
	for _, c := range cases {
		if got := detect("linux", path, c.r); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	if got := detect("darwin", "/opt/homebrew/Cellar/takt/0.2.0/bin/takt", &fakeRunner{}); got.Manager != Homebrew {
		t.Errorf("Homebrew's Cellar: %+v", got)
	}
	if got := detect("linux", "/home/linuxbrew/.linuxbrew/Cellar/takt/0.2.0/bin/takt", &fakeRunner{}); got.Manager != Homebrew {
		t.Errorf("Linux's Homebrew: %+v", got)
	}
	for _, goos := range []string{"linux", "darwin"} {
		if got := detect(goos, "/nix/store/0c2yxm2rjqlwz1gf2n1bjdpknbh6ylr5-takt-0.2.0/bin/takt", &fakeRunner{has: map[string]bool{"pacman": true}}); got.Manager != Nix || got.Package != "takt" {
			t.Errorf("the Nix store on %s: %+v", goos, got)
		}
	}
	if got := detect("darwin", "/usr/local/lib/takt/takt", &fakeRunner{}); got.Packaged() {
		t.Errorf("a copy of its own: %+v", got)
	}
}

// Apply, as root: apt refreshes Takt's source alone, finds the exact
// version, and installs it.
func TestApplyAsksAptForTheExactVersion(t *testing.T) {
	sources := filepath.Join(t.TempDir(), "plenty.sources")
	os.WriteFile(sources, []byte("Types: deb\n"), 0o644)
	old := AptSources
	AptSources = sources
	t.Cleanup(func() { AptSources = old })
	install := "apt-get install -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold takt=0.2.0"
	r := &fakeRunner{answers: map[string]string{
		"apt-get update -qq -o Dir::Etc::sourcelist=" + sources + " -o Dir::Etc::sourceparts=- -o APT::Get::List-Cleanup=0": "",
		"apt-cache madison takt": "      takt |      0.2.0 | https://pkgs.example/apt stable/main amd64 Packages\n      takt |      0.1.0 | https://pkgs.example/apt stable/main amd64 Packages\n",
		install:                  "",
	}}
	res := Apply(context.Background(), aptOwner, "0.1.0", "0.2.0", r)
	if !res.OK {
		t.Fatalf("not applied: %+v (ran %q)", res, r.ran)
	}
	if r.ran[len(r.ran)-1] != install {
		t.Errorf("ran %q", r.ran)
	}

	// The repository doesn't have it yet: nothing is installed, and it says so.
	r = &fakeRunner{answers: map[string]string{"apt-cache madison takt": "      takt |      0.1.0 | https://pkgs.example/apt stable/main amd64 Packages\n"}}
	res = Apply(context.Background(), aptOwner, "0.1.0", "0.2.0", r)
	if res.OK || !strings.Contains(res.Detail, "doesn't offer takt 0.2.0 yet") {
		t.Errorf("result %+v", res)
	}
	for _, line := range r.ran {
		if strings.HasPrefix(line, "apt-get install") {
			t.Errorf("installed anyway: %q", line)
		}
	}
}

func TestRequestAndResult(t *testing.T) {
	state := t.TempDir()
	if err := WriteRequest(state, "0.2.0+abc"); err == nil {
		t.Error("asked root for a development build")
	}
	if err := WriteRequest(state, "0.2.0"); err != nil {
		t.Fatal(err)
	}
	if want, ok := TakeRequest(state); !ok || want != "0.2.0" {
		t.Fatalf("took %q %v", want, ok)
	}
	if _, ok := TakeRequest(state); ok {
		t.Error("a request is taken once")
	}
	// A link in the account's folder is never followed.
	target := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(target, []byte("0.3.0\n"), 0o600)
	os.Symlink(target, filepath.Join(state, RequestFile))
	if _, ok := TakeRequest(state); ok {
		t.Error("followed a link")
	}

	now := time.Now()
	r := Result{Want: "0.2.0", Detail: "apt doesn't offer takt 0.2.0 yet", At: now.Add(-time.Minute)}
	if err := WriteResult(state, r); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadResult(state)
	if !ok || got.Detail != r.Detail || !got.Fresh("0.2.0", now) || got.Fresh("0.3.0", now) || got.Fresh("0.2.0", now.Add(2*time.Hour)) {
		t.Errorf("result %+v", got)
	}
}

// A release's build is taken only when checksums.txt carries the release
// key's signature and the archive matches it.
func TestFetcherChecksTheSignedChecksums(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	body := []byte("the new takt")
	tw.WriteHeader(&tar.Header{Name: "./takt", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write(body)
	tw.Close()
	gz.Close()
	archive := "takt_0.2.0_linux_amd64.tar.gz"
	sum := sha256.Sum256(tgz.Bytes())
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archive))
	files := map[string][]byte{"/checksums.txt": sums, "/checksums.txt.sig": ed25519.Sign(priv, sums), "/" + archive: tgz.Bytes()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("TAKT_RELEASE_URL", srv.URL)

	var progress []int
	f := &Fetcher{Client: srv.Client(), Key: pub, Progress: func(p int) { progress = append(progress, p) }}
	got, err := f.Build(context.Background(), "0.2.0", "takt-linux-amd64")
	if err != nil || string(got) != string(body) {
		t.Fatalf("Build = %q, %v", got, err)
	}

	if len(progress) == 0 || progress[len(progress)-1] != 100 || slices.Contains(progress[:len(progress)-1], 100) {
		t.Fatalf("expected one archive download, got %v", progress)
	}
	other, _, _ := ed25519.GenerateKey(nil)
	if _, err := (&Fetcher{Client: srv.Client(), Key: other}).Build(context.Background(), "0.2.0", "takt-linux-amd64"); err == nil {
		t.Error("took checksums signed with another key")
	}
	delete(files, "/checksums.txt.sig")
	if _, err := (&Fetcher{Client: srv.Client(), Key: pub}).Build(context.Background(), "0.2.0", "takt-linux-amd64"); err == nil {
		t.Error("took unsigned checksums")
	}
	files["/checksums.txt.sig"] = ed25519.Sign(priv, sums)
	files["/"+archive] = append(tgz.Bytes(), 0)
	if _, err := (&Fetcher{Client: srv.Client(), Key: pub}).Build(context.Background(), "0.2.0", "takt-linux-amd64"); err == nil {
		t.Error("took an archive that doesn't match its checksum")
	}
}

func TestArchiveFor(t *testing.T) {
	for build, want := range map[string][2]string{
		"takt-darwin-arm64":             {"takt_0.2.0_darwin_arm64.tar.gz", "takt"},
		"takt-windows-amd64.exe":        {"takt_0.2.0_windows_amd64.zip", "takt.exe"},
		"takt-worker-windows-arm64.exe": {"takt_0.2.0_windows_arm64.zip", "takt-worker.exe"},
	} {
		a, m, err := ArchiveFor(build, "0.2.0")
		if err != nil || a != want[0] || m != want[1] {
			t.Errorf("%s: %s %s %v", build, a, m, err)
		}
	}
}

const pacmanOptionsAnswer = "[options]\nDBPath = /var/lib/pacman/\nSigLevel = PackageRequired\n[core]\nServer = https://mirror/core\n[plenty-beta]\nServer = https://pkgs/beta\n[plenty]\nServer = https://pkgs\n"

func signedSection(server string) string {
	return "Usage = All\nSigLevel = PackageRequired\nSigLevel = PackageTrustedOnly\nSigLevel = DatabaseRequired\nServer = " + server + "\n"
}

// pacmanAt makes refreshPacman write its configuration to a known file, and
// keep it, so a test can name the command and read what pacman was handed.
func pacmanAt(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pacman.conf")
	old := pacmanConfig
	pacmanConfig = func(data string) (string, func(), error) {
		return path, func() {}, os.WriteFile(path, []byte(data), 0o600)
	}
	t.Cleanup(func() { pacmanConfig = old })
	return path
}

// A machine on Arch follows its coordinator without a full upgrade: pacman
// refreshes Takt's own repositories, and no other, before it says what it
// offers. The rules pacman checks signatures by are the machine's own.
func TestPacmanRefreshesOnlyTaktsRepositories(t *testing.T) {
	path := pacmanAt(t)
	refresh := "pacman -Sy --noconfirm --config " + path
	r := &fakeRunner{answers: map[string]string{
		"pacman-conf --repo-list":        "core\nextra\nplenty-beta\nplenty\n",
		"pacman-conf --repo plenty-beta": signedSection("https://pkgs/beta"),
		"pacman-conf --repo plenty":      signedSection("https://pkgs"),
		"pacman-conf":                    pacmanOptionsAnswer,
		refresh:                          "",
		"pacman -Si takt":                "Repository : plenty-beta\nVersion : 0.2.0rc.1-1\n\nRepository : plenty\nVersion : 0.1.0-1\n",
		"pacman -S --noconfirm takt":     "",
	}}
	res := Apply(context.Background(), pacmanOwner, "0.1.0", "0.2.0-rc.1", r)
	if !res.OK {
		t.Fatalf("the update: %+v\nran %q", res, r.ran)
	}
	at := func(line string) int { return slices.Index(r.ran, line) }
	if at(refresh) < 0 || at(refresh) > at("pacman -Si takt") || at("pacman -Si takt") > at("pacman -S --noconfirm takt") {
		t.Fatalf("ran %q, want the refresh, then the question, then the install", r.ran)
	}
	conf, _ := os.ReadFile(path)
	want := "[options]\nDBPath = /var/lib/pacman/\nSigLevel = PackageRequired\n[plenty-beta]\n" + strings.TrimSpace(signedSection("https://pkgs/beta")) + "\n[plenty]\n" + strings.TrimSpace(signedSection("https://pkgs")) + "\n"
	if string(conf) != want {
		t.Fatalf("pacman was handed\n%s\nwant\n%s", conf, want)
	}
}

// Takt never refreshes a repository pacman would install unsigned packages
// from, and with none of its repositories in pacman.conf it refreshes
// nothing: pacman answers from what it knew.
func TestPacmanLeavesAnUnsignedRepositoryAlone(t *testing.T) {
	for _, tc := range []struct{ name, level string }{
		{"optional signatures", "SigLevel = PackageOptional\nSigLevel = PackageTrustedOnly\n"},
		{"any key", "SigLevel = PackageRequired\nSigLevel = PackageTrustAll\n"},
		{"no rule", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pacmanAt(t)
			r := &fakeRunner{answers: map[string]string{
				"pacman-conf --repo-list":   "core\nplenty\n",
				"pacman-conf --repo plenty": tc.level + "Server = https://pkgs\n",
				"pacman-conf":               pacmanOptionsAnswer,
				"pacman -Si takt":           "Version : 0.1.0-1\n",
			}}
			offered, err := Offered(context.Background(), pacmanOwner, r)
			if err != nil || len(offered) != 1 || offered[0] != "0.1.0-1" {
				t.Fatalf("offered %v, %v", offered, err)
			}
			for _, line := range r.ran {
				if strings.HasPrefix(line, "pacman -Sy") {
					t.Fatalf("it refreshed an unsigned repository: %q", r.ran)
				}
			}
		})
	}
	r := &fakeRunner{answers: map[string]string{"pacman-conf --repo-list": "core\nextra\n", "pacman -Si takt": "Version : 0.1.0-1\n"}}
	if _, err := Offered(context.Background(), pacmanOwner, r); err != nil || len(r.ran) != 2 {
		t.Fatalf("without Takt's repositories it ran %q (%v)", r.ran, err)
	}
}
