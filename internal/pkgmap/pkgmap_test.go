package pkgmap

import (
	"strings"
	"testing"
)

func TestInstallCommandsByOS(t *testing.T) {
	if got := InstallCommand([]string{"mutool", "pdftoppm"}, "linux", "pacman"); got != "sudo pacman -S --needed mupdf-tools poppler" {
		t.Fatalf("pacman: got %q", got)
	}
	if got := InstallCommand([]string{"mutool", "vips"}, "linux", "apt"); got != "sudo apt install -y mupdf-tools libvips-tools" {
		t.Fatalf("apt: got %q", got)
	}
	if got := InstallCommand([]string{"mutool", "soffice"}, "darwin", "brew"); !strings.Contains(got, "brew install mupdf") || !strings.Contains(got, "brew install --cask libreoffice") {
		t.Fatalf("brew: got %q", got)
	}
	if got := InstallCommand([]string{"mutool"}, "windows", "winget"); got != "winget install ArtifexSoftware.MuPDF" {
		t.Fatalf("winget: got %q", got)
	}
}
