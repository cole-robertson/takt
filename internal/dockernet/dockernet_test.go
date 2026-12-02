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
