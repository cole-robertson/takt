package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The --here refusal's way out said "TAKT_USER=1 before the installer":
// it gives the exact line now, after the uninstall it needs (the installer
// run over a whole-machine install updates that).
func TestHereRefusalGivesTheExactInstallLine(t *testing.T) {
	if !strings.HasSuffix(HereRefusedOnWindowsSystem, "takt uninstall, then in PowerShell: $env:TAKT_USER=1; irm https://takt.now/install.ps1 | iex") {
		t.Fatalf("%q", HereRefusedOnWindowsSystem)
	}
	if strings.Contains(HereRefusedOnWindowsSystem, "before the installer") {
		t.Fatalf("%q", HereRefusedOnWindowsSystem)
	}
}

// A staged supervisor goes in place for the next logon, the running one
// moved aside under a name of its own; an install from before versions
// gets takt.exe.new over takt.exe. Nothing staged changes nothing.
func TestApplyPendingUpdates(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) { _ = os.WriteFile(filepath.Join(dir, name), []byte(s), 0o755) }
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(dir, name)); return string(b) }
	write("takt.exe", "old")
	write(winServiceExe, "old supervisor")
	if err := applyPendingUpdates(dir); err != nil || read("takt.exe") != "old" || read(winServiceExe) != "old supervisor" {
		t.Fatalf("nothing staged: %v", err)
	}
	write("takt.exe.new", "new")
	write(winServiceExe+".new", "new supervisor")
	write(winServiceExe+".old", "an older one, still open")
	if err := applyPendingUpdates(dir); err != nil {
		t.Fatal(err)
	}
	aside, _ := filepath.Glob(filepath.Join(dir, winServiceExe+".old-*"))
	if read("takt.exe") != "new" || read(winServiceExe) != "new supervisor" || len(aside) != 1 || read(filepath.Base(aside[0])) != "old supervisor" {
		t.Fatalf("%q %q %v", read("takt.exe"), read(winServiceExe), aside)
	}
}

// Each build lives under its version, and `current` says which one the
// supervisor starts: an update adds a build instead of renaming over a
// running one, and builds nothing runs any more go.
func TestVersionedBuilds(t *testing.T) {
	dir := t.TempDir()
	if got := supervisedExe(dir); got != filepath.Join(dir, "takt.exe") {
		t.Fatalf("before versions: %s", got)
	}
	_ = os.MkdirAll(filepath.Join(dir, "versions"), 0o755)
	for _, v := range []string{"0.1.0+a", "0.1.0+b"} {
		_ = os.WriteFile(versionedExe(dir, v), []byte(v), 0o755)
	}
	_ = os.WriteFile(versionedExe(dir, "0.1.0+c")+".download", []byte("half"), 0o644)
	if err := setCurrentVersion(dir, "0.1.0+missing"); err != nil {
		t.Fatal(err)
	}
	if got := supervisedExe(dir); got != filepath.Join(dir, "takt.exe") {
		t.Fatalf("current names a build that isn't there: %s", got)
	}
	_ = setCurrentVersion(dir, "0.1.0+b")
	if currentVersion(dir) != "0.1.0+b" || supervisedExe(dir) != versionedExe(dir, "0.1.0+b") {
		t.Fatalf("%q %s", currentVersion(dir), supervisedExe(dir))
	}
	unused := unusedBuilds(dir, "0.1.0+b", "")
	if len(unused) != 2 || filepath.Base(unused[0]) != "takt-0.1.0+a.exe" || filepath.Base(unused[1]) != "takt-0.1.0+c.exe.download" {
		t.Fatalf("%v", unused)
	}
	if !pathHas(`C:\Windows;C:\Program Files\Git\bin\;D:\x`, `c:\program files\git\bin`) || pathHas(`C:\Windows`, `C:\Win`) {
		t.Fatal("pathHas")
	}
}

// Windows lists every display adapter; Takt offers the real cards, and
// leaves NVIDIA ones to nvidia-smi when it answers.
func TestWMIGPUs(t *testing.T) {
	out := "AMD Radeon(TM) 890M Graphics|PCI\\VEN_1002&DEV_150E&SUBSYS_1DF31043&REV_C1\\4&35FE04F8&0&0041|536870912\r\n" +
		"NVIDIA GeForce RTX 4070|PCI\\VEN_10DE&DEV_2786&SUBSYS_00000000&REV_A1\\4&1|4293918720\r\n" +
		"Microsoft Basic Display Adapter|ROOT\\BASICDISPLAY\\0000|\r\n" +
		"Intel(R) Arc(TM) A770 Graphics|PCI\\VEN_8086&DEV_56A0&SUBSYS_00000000&REV_08\\6&1|4293918720\r\n\r\n"
	rows := parseWMICards(out)
	if len(rows) != 4 {
		t.Fatalf("%+v", rows)
	}
	gpus := wmiHostGPUs(rows, false)
	if len(gpus) != 3 || gpus[0].Vendor != "amd" || !gpus[0].Shared || gpus[1].Vendor != "nvidia" || gpus[2].Vendor != "intel" || gpus[2].Shared {
		t.Fatalf("%+v", gpus)
	}
	if gpus := wmiHostGPUs(rows, true); len(gpus) != 2 || gpus[0].Vendor != "amd" || gpus[1].Vendor != "intel" {
		t.Fatalf("with nvidia-smi: %+v", gpus)
	}
}
