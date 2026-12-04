package worker

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

// utf16le is s as the WSL stub and the inbox wsl.exe print it.
func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}

// What a fresh Windows 11 Pro without WSL printed for `wsl --status`, as
// seen in a Takt Windows VM: UTF-16 on stderr even with WSL_UTF8=1.
const wslStubOutput = "The Windows Subsystem for Linux is not installed. You can install by running 'wsl.exe --install'.\r\n\r\nFor more information please visit https://aka.ms/wslinstall\r\n"

func TestDecodeWSLOutputReadsUTF16AndUTF8(t *testing.T) {
	for name, raw := range map[string][]byte{
		"utf-16le":     utf16le(wslStubOutput),
		"utf-16le bom": append([]byte{0xff, 0xfe}, utf16le(wslStubOutput)...),
		"utf-8":        []byte(wslStubOutput),
	} {
		got := decodeWSLOutput(raw)
		if !strings.HasPrefix(got, "The Windows Subsystem for Linux is not installed.") || strings.ContainsAny(got, "\x00\r") {
			t.Errorf("%s: %q", name, got)
		}
		if !wslNotInstalled(got) {
			t.Errorf("%s: not read as WSL missing", name)
		}
	}
	if got := decodeWSLOutput([]byte("Ubuntü\n")); got != "Ubuntü\n" {
		t.Errorf("UTF-8 with non-ASCII: %q", got)
	}
}

func TestParseWhatWSLSays(t *testing.T) {
	version := "WSL version: 2.3.26.0\nKernel version: 5.15.167.4-1\nWSLg version: 1.0.65\nWindows version: 10.0.26100.2605\n"
	if v := parseWSLVersion(version); v != "2.3.26.0" {
		t.Errorf("version %q", v)
	}
	if v := parseWSLVersion(wslStubOutput); v != "" {
		t.Errorf("the stub has no version: %q", v)
	}
	ok := "Default Distribution: Ubuntu\nDefault Version: 2\n"
	if p := parseWSLStatus(ok); p != "" {
		t.Errorf("a working WSL: %q", p)
	}
	bad := "Default Version: 2\n\nWSL2 is not supported with your current machine configuration.\nPlease enable the \"Virtual Machine Platform\" optional component and ensure virtualization is enabled in the BIOS.\n"
	if p := parseWSLStatus(bad); p != "WSL2 is not supported with your current machine configuration" {
		t.Errorf("WSL 2 unsupported: %q", p)
	}
	list := "Ubuntu\ntakt-linux\ndocker-desktop\n\n"
	if got := parseWSLList(list); !slices.Equal(got, []string{"Ubuntu", "takt-linux", "docker-desktop"}) {
		t.Errorf("list %q", got)
	}
	if got := parseWSLList("Windows Subsystem for Linux has no installed distributions.\nYou can resolve this by installing a distribution.\n"); len(got) != 0 {
		t.Errorf("WSL's message read as distros: %q", got)
	}
	for in, want := range map[string]struct {
		h, f bool
		vmp  int
		ok   bool
	}{
		"True|True|2\r\n":                 {true, true, 2, true}, // seen in a Takt Windows VM
		"False|True|1":                    {false, true, 1, true},
		"False|False|":                    {false, false, 0, true}, // CIM didn't list the feature
		"True|True|3":                     {true, true, 0, true},   // absent counts as unknown
		"Get-CimInstance : Access denied": {false, false, 0, false},
	} {
		h, f, vmp, ok := parseWSLVirt(in)
		if h != want.h || f != want.f || vmp != want.vmp || ok != want.ok {
			t.Errorf("%q: %v %v %d %v", in, h, f, vmp, ok)
		}
	}
}

// What a Windows machine lacks for WSL 2 and what fixes it, in the order
// to do it, each once and as an administrator where it must.
func TestWSLHostProblemAndFix(t *testing.T) {
	ready := wslHost{Exe: true, Installed: true, Version: "2.3.26.0", VMP: 1, Hypervisor: true, Known: true}
	for _, tc := range []struct {
		name         string
		h            wslHost
		missing, fix string
	}{
		{"ready", ready, "", ""},
		{"inbox WSL, CIM unknown", wslHost{Exe: true, Installed: true}, "", ""},
		{"no wsl.exe", wslHost{}, "this Windows has no WSL (it needs Windows 10 version 2004 or later, or Windows 11)", "update Windows"},
		{"not installed", wslHost{Exe: true, VMP: 2, Hypervisor: true, FirmwareVirt: true, Known: true}, "WSL isn't installed", wslInstallFix},
		{"not installed, firmware off", wslHost{Exe: true, VMP: 2, Known: true},
			"virtualization is off in the firmware; WSL isn't installed", firmwareFix + ", then " + wslInstallFix},
		{"VMP off", wslHost{Exe: true, Installed: true, VMP: 2, Known: true, FirmwareVirt: true},
			"the Virtual Machine Platform feature is off, so WSL can't run WSL 2", wslVMPFix},
		{"WSL 2 unsupported, CIM unknown", wslHost{Exe: true, Installed: true, WSL2Problem: "WSL2 is not supported with your current machine configuration"},
			"WSL can't run WSL 2 (WSL2 is not supported with your current machine configuration)", wslVMPFix},
		{"VMP on, no restart yet", wslHost{Exe: true, Installed: true, VMP: 1, Known: true, FirmwareVirt: true},
			"the Virtual Machine Platform is on but its hypervisor isn't running", whpxRestartFix},
		// Setup turned WSL's features on and asked for a restart: before
		// it, the restart is all there is to do.
		{"not installed, restart pending", wslHost{Exe: true, VMP: 2, Known: true, FirmwareVirt: true, RestartPending: true},
			wslWaitsForRestart, "restart Windows"},
		{"VMP on, restart pending", wslHost{Exe: true, Installed: true, VMP: 1, Known: true, FirmwareVirt: true, RestartPending: true},
			wslWaitsForRestart, "restart Windows"},
		{"ready, restart pending for something else", wslHost{Exe: true, Installed: true, VMP: 1, Hypervisor: true, Known: true, RestartPending: true}, "", ""},
		{"firmware off, restart pending", wslHost{Exe: true, VMP: 2, Known: true, RestartPending: true},
			"virtualization is off in the firmware; WSL isn't installed", firmwareFix + ", then " + wslInstallFix},
		// After the restart, the inbox wsl.exe asks to be updated.
		{"features on, WSL not updated in", wslHost{Exe: true, VMP: 1, Hypervisor: true, Known: true, NeedsUpdate: true},
			"WSL needs an update before it runs", wslUpdateFix},
	} {
		missing, fix := tc.h.problem()
		if missing != tc.missing || fix != tc.fix {
			t.Errorf("%s: %q / %q", tc.name, missing, fix)
		}
		if strings.Contains(missing+fix, "\u2014") {
			t.Errorf("%s: an em dash", tc.name)
		}
	}
	for _, f := range []string{wslInstallFix, wslVMPFix} {
		if !strings.Contains(f, "wsl --install --no-distribution") || !strings.Contains(f, "administrator") || !strings.Contains(f, "restart Windows") {
			t.Errorf("fix %q", f)
		}
	}
	if !strings.HasPrefix(wslUpdateFix, "wsl --update") || !strings.Contains(wslUpdateFix, "administrator") || strings.Contains(wslUpdateFix, "restart") {
		t.Errorf("update fix %q", wslUpdateFix)
	}
}

func TestWSLSizeFollowsWSLConfig(t *testing.T) {
	for _, tc := range []struct {
		cfg        string
		mem, cores int
		note       string
	}{
		{"", 16384, 16, "WSL's defaults: half the memory, every processor"},
		{"[wsl2]\nmemory=8GB\nprocessors=4\n", 8192, 4, "memory and processors from .wslconfig"},
		{"[wsl2]\r\nmemory = 12gb # more for builds\r\n", 12288, 16, "memory from .wslconfig, the rest WSL's default"},
		{"[experimental]\nmemory=2GB\n[wsl2]\nprocessors=6\nswap=0\n", 16384, 6, "processors from .wslconfig, the rest WSL's default"},
		{"[wsl2]\nmemory=4096MB\n", 4096, 16, "memory from .wslconfig, the rest WSL's default"},
		{"[wsl2]\nmemory=64GB\nprocessors=64\n", 32768, 16, "memory and processors from .wslconfig"}, // never more than the machine
		{"[wsl2]\nmemory=lots\n", 16384, 16, "WSL's defaults: half the memory, every processor"},
	} {
		mem, cores, note := wslSize(tc.cfg, 32768, 16)
		if mem != tc.mem || cores != tc.cores || note != tc.note {
			t.Errorf("%q: %d MB, %d cores, %q", tc.cfg, mem, cores, note)
		}
	}
	d := wslDocker("amd64", 8192, 4)
	if d.Platform != "linux/amd64" || d.MemMB != 8192 || d.CPUs != 4 || !d.Compose {
		t.Errorf("%+v", d)
	}
}

func TestWSLPathAndCommands(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\dev\AppData\Local\takt\cache\mirrors\abc.git`: "/mnt/c/Users/dev/AppData/Local/takt/cache/mirrors/abc.git",
		`d:\takt\`: "/mnt/d/takt",
		`E:`:       "/mnt/e",
	} {
		if got, ok := wslPath(in); !ok || got != want {
			t.Errorf("%s: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{`\\server\share\takt`, `/home/x`, `1:\x`} {
		if got, ok := wslPath(in); ok {
			t.Errorf("%s mapped to %q", in, got)
		}
	}
	if got := strings.Join(wslExecArgs("takt", "/usr/local/bin/takt", "worker", "vm-container"), " "); got != "--distribution takt-linux --user takt --cd / --exec /usr/local/bin/takt worker vm-container" {
		t.Errorf("exec: %s", got)
	}
	if got := strings.Join(wslImportArgs(`C:\c\linux-vm\wsl`, `C:\c\linux-vm\rootfs.tar`), " "); got != `--import takt-linux C:\c\linux-vm\wsl C:\c\linux-vm\rootfs.tar --version 2` {
		t.Errorf("import: %s", got)
	}
	if got := strings.Join(wslTerminateArgs(), " "); got != "--terminate takt-linux" {
		t.Errorf("terminate: %s", got)
	}
	for arch, r := range wslRootfs {
		if !strings.HasPrefix(r.URL, "https://dl-cdn.alpinelinux.org/alpine/"+wslAlpineBranch+"/") || len(r.SHA256) != 64 {
			t.Errorf("%s rootfs %+v", arch, r)
		}
	}
}

func TestWSLScripts(t *testing.T) {
	s := wslProvisionScript("192.168.1.5 coord.local # takt")
	for _, want := range []string{
		"appendWindowsPath = false",
		"default = takt",
		"apk add --no-cache -q docker docker-cli-compose docker-cli-buildx git",
		"/alpine/" + wslAlpineBranch + "/community",
		"adduser -D -u 1000 -s /bin/sh takt",
		"addgroup takt docker",
		"safe.directory '*'",
		"exec dockerd --group docker",
		"sed -i '/# takt$/d' /etc/hosts && echo '192.168.1.5 coord.local # takt' >> /etc/hosts",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("provision lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(wslProvisionScript(""), "/etc/hosts") {
		t.Error("a hosts line with no address")
	}
	// The distro installs takt from the build Windows staged, through
	// /mnt/c: a Windows coordinator's 127.0.0.1:7743 is the distro itself
	// in WSL 2's NAT, and curl failed to connect there.
	live := wslTaktInstallScript("/mnt/c/ProgramData/takt/cache/linux-vm/takt-linux-amd64", "0.1.0+x", false)
	for _, want := range []string{
		"[ \"$(cat /usr/local/lib/takt.version 2>/dev/null)\" = '0.1.0+x' ] && exit 0",
		"install -m 755 '/mnt/c/ProgramData/takt/cache/linux-vm/takt-linux-amd64' /usr/local/bin/takt.new\n",
		"mv -f /usr/local/bin/takt.new /usr/local/bin/takt\n",
		"echo '0.1.0+x' > /usr/local/lib/takt.version\n",
	} {
		if !strings.Contains(live, want) {
			t.Errorf("install lacks %q:\n%s", want, live)
		}
	}
	for _, net := range []string{"curl", "wget", "http"} {
		if strings.Contains(live, net) {
			t.Errorf("install reaches the network (%s):\n%s", net, live)
		}
	}
	canary := wslTaktInstallScript("/mnt/c/x/takt-linux-arm64-canary", "0.2.0", true)
	if !strings.Contains(canary, "/usr/local/bin/takt-canary.new /usr/local/bin/takt-canary\n") || !strings.Contains(canary, "takt-canary.version") || strings.Contains(canary, "/usr/local/bin/takt\n") {
		t.Errorf("canary:\n%s", canary)
	}
}

func TestCopyArtifactsAndJobWorkDir(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(src, "out", "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "out", "report.xml"), []byte("<ok/>"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "out", "sub", "x.log"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "README"), []byte("r"), 0o644)
	n, err := copyArtifacts(src, dst, []string{"out/*.xml", "out/sub/*", "missing/*", "../*"})
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "out", "report.xml")); string(b) != "<ok/>" {
		t.Errorf("report %q", b)
	}
	if _, err := os.Stat(filepath.Join(dst, "README")); err == nil {
		t.Error("copied what no pattern asked for")
	}
	// It runs in the Linux VM; on Windows its paths are Windows' own.
	cases := map[string]string{"": "/r", "pkg/a": filepath.Join("/r", "pkg", "a"), "../x": "/r", "..": "/r"}
	if filepath.IsAbs("/etc") {
		cases["/etc"] = "/r"
	}
	for sub, want := range cases {
		if got := jobWorkDir("/r", sub); got != want {
			t.Errorf("%q: %q", sub, got)
		}
	}
}
