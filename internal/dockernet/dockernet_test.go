package dockernet

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// AlmaLinux 10's cloud kernel (kernel-core alone) has nf_nat but none of
// the xt_ modules or nft_compat; a loaded module or a built-in one counts.
func TestMissingIn(t *testing.T) {
	root := t.TempDir()
	rel := "6.12.0-264.16.1.el10_3.x86_64"
	dir := filepath.Join(root, "lib", rel)
	sys := filepath.Join(root, "sys")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dep := "kernel/net/netfilter/nf_nat.ko.xz: kernel/net/netfilter/nf_conntrack.ko.xz\nkernel/net/netfilter/xt_conntrack.ko.zst:\n"
	if err := os.WriteFile(filepath.Join(dir, "modules.dep"), []byte(dep), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "modules.builtin"), []byte("kernel/net/bridge/br_netfilter.ko\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sys, "nft_compat"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := MissingIn(rel, sys, filepath.Join(root, "lib"), Needed)
	if !slices.Equal(got, []string{"xt_addrtype", "xt_MASQUERADE"}) {
		t.Fatalf("missing %q", got)
	}
	if got := MissingIn("other", sys, filepath.Join(root, "lib"), Needed); got != nil {
		t.Fatalf("no module tree: %q", got)
	}
}

func TestRHELFamilyAndFix(t *testing.T) {
	for osr, want := range map[string]bool{
		"NAME=\"AlmaLinux\"\nID=\"almalinux\"\nID_LIKE=\"rhel centos fedora\"\n": true,
		"ID=fedora\n": true,
		"ID=rocky\nID_LIKE=\"rhel centos fedora\"\n": true,
		"ID=debian\n":                 false,
		"ID=ubuntu\nID_LIKE=debian\n": false,
		"ID=arch\n":                   false,
	} {
		if RHELFamily(osr) != want {
			t.Errorf("%q: want %v", osr, want)
		}
	}
	rel := "6.12.0-264.16.1.el10_3.x86_64"
	if got := Fix(rel, true); got != "sudo dnf install kernel-modules-"+rel+" kernel-modules-extra-"+rel+" && sudo systemctl reset-failed docker && sudo systemctl restart docker" {
		t.Fatalf("rhel fix %q", got)
	}
	if got := Fix(rel, false); !strings.Contains(got, rel) || strings.Contains(got, "dnf") {
		t.Fatalf("other fix %q", got)
	}
}

// A kernel update removes the running kernel's module tree before the
// machine reboots: that's a stale kernel, and a reboot is the fix.
func TestStaleKernelIn(t *testing.T) {
	root := t.TempDir()
	lib, usr := filepath.Join(root, "lib"), filepath.Join(root, "usr")
	for _, d := range []string{filepath.Join(usr, "6.18.2-arch1-1", "kernel"), filepath.Join(usr, "extramodules-6.18-arch1"), lib} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	roots := []string{lib, usr, filepath.Join(root, "absent")}
	if got, ok := StaleKernelIn("6.17.9-arch1-1", roots); !ok || got != "6.18.2-arch1-1" {
		t.Fatalf("stale: %q %v", got, ok)
	}
	if _, ok := StaleKernelIn("6.18.2-arch1-1", roots); ok {
		t.Fatal("running kernel's tree is there: not stale")
	}
	if _, ok := StaleKernelIn("6.17.9-arch1-1", []string{lib}); ok {
		t.Fatal("no module trees at all (a container): can't tell")
	}
}
