package distro

import "testing"

func TestFamilyFromOSRelease(t *testing.T) {
	for _, c := range []struct{ release, want string }{
		{"ID=arch\n", Arch},
		{"ID=endeavouros\nID_LIKE=arch\n", Arch},
		{"ID=fedora\n", Fedora},
		{`ID="almalinux"` + "\n" + `ID_LIKE="rhel centos fedora"` + "\n", Fedora},
		{"ID=debian\n", Debian},
		{"ID=raspbian\nID_LIKE=debian\n", Debian},
		{"ID=ubuntu\nID_LIKE=debian\n", Ubuntu},
		{"ID=pop\nID_LIKE=\"ubuntu debian\"\n", Ubuntu},
		{"ID=alpine\n", Alpine},
		{"ID=opensuse-tumbleweed\nID_LIKE=\"opensuse suse\"\n", SUSE},
		{"ID=gentoo\n", ""},
		{"", ""},
	} {
		if got := Family(c.release); got != c.want {
			t.Errorf("Family(%q) = %q, want %q", c.release, got, c.want)
		}
	}
}

func TestArchInstallsWithAFullUpgrade(t *testing.T) {
	if got := InstallCommand(Arch, "git", "acl"); got != "sudo pacman -Syu --needed git acl" {
		t.Fatal(got)
	}
	if got := InstallCommand("", "git"); got != "" {
		t.Fatalf("an unknown family has no command, got %q", got)
	}
}
