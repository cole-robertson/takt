package worker

import (
	"os"
	"path/filepath"
	"testing"
)

// An update staged beside the programs goes in place when the supervisor
// next starts the worker: takt.exe at once, the supervisor itself moved
// aside (it runs) for the next logon. Nothing staged changes nothing.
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
	write(winServiceExe+".old", "older supervisor")
	if err := applyPendingUpdates(dir); err != nil {
		t.Fatal(err)
	}
	if read("takt.exe") != "new" || read(winServiceExe) != "new supervisor" || read(winServiceExe+".old") != "old supervisor" {
		t.Fatalf("%q %q %q", read("takt.exe"), read(winServiceExe), read(winServiceExe+".old"))
	}
	for _, f := range []string{"takt.exe.new", winServiceExe + ".new"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Fatalf("%s left behind", f)
		}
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
