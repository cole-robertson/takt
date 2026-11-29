package pkgmap

import (
	"fmt"
	"strings"
)

// Packages maps a CLI tool binary name to package names per package manager.
type Packages struct {
	Pacman string
	Apt    string
	Dnf    string
	Brew   string
	Winget string
}

var catalog = map[string]Packages{
	"mutool":     {Pacman: "mupdf-tools", Apt: "mupdf-tools", Dnf: "mupdf", Brew: "mupdf", Winget: "ArtifexSoftware.MuPDF"},
	"pdftoppm":   {Pacman: "poppler", Apt: "poppler-utils", Dnf: "poppler-utils", Brew: "poppler", Winget: "oschwartz10612.Poppler"},
	"pdftotext":  {Pacman: "poppler", Apt: "poppler-utils", Dnf: "poppler-utils", Brew: "poppler", Winget: "oschwartz10612.Poppler"},
	"vips":       {Pacman: "libvips", Apt: "libvips-tools", Dnf: "vips-tools", Brew: "vips", Winget: "libvips.libvips"},
	"ffmpeg":     {Pacman: "ffmpeg", Apt: "ffmpeg", Dnf: "ffmpeg", Brew: "ffmpeg", Winget: "Gyan.FFmpeg"},
	"ffprobe":    {Pacman: "ffmpeg", Apt: "ffmpeg", Dnf: "ffmpeg", Brew: "ffmpeg", Winget: "Gyan.FFmpeg"},
	"magick":     {Pacman: "imagemagick", Apt: "imagemagick", Dnf: "ImageMagick", Brew: "imagemagick", Winget: "ImageMagick.ImageMagick"},
	"convert":    {Pacman: "imagemagick", Apt: "imagemagick", Dnf: "ImageMagick", Brew: "imagemagick", Winget: "ImageMagick.ImageMagick"},
	"soffice":    {Pacman: "libreoffice-still", Apt: "libreoffice", Dnf: "libreoffice", Brew: "--cask libreoffice", Winget: "TheDocumentFoundation.LibreOffice"},
	"tesseract":  {Pacman: "tesseract", Apt: "tesseract-ocr", Dnf: "tesseract", Brew: "tesseract", Winget: "UB-Mannheim.TesseractOCR"},
	"gs":         {Pacman: "ghostscript", Apt: "ghostscript", Dnf: "ghostscript", Brew: "ghostscript", Winget: "ArtifexSoftware.Ghostscript"},
	"chrome":     {Pacman: "chromium", Apt: "chromium", Dnf: "chromium", Brew: "--cask chromium", Winget: "Google.Chrome"},
	"chromium":   {Pacman: "chromium", Apt: "chromium", Dnf: "chromium", Brew: "--cask chromium", Winget: "Google.Chrome"},
	"psql":       {Pacman: "postgresql", Apt: "postgresql", Dnf: "postgresql-server", Brew: "postgresql@17", Winget: "PostgreSQL.PostgreSQL.17"},
	"pg_ctl":     {Pacman: "postgresql", Apt: "postgresql", Dnf: "postgresql-server", Brew: "postgresql@17", Winget: "PostgreSQL.PostgreSQL.17"},
	"sqlite3":    {Pacman: "sqlite", Apt: "sqlite3", Dnf: "sqlite", Brew: "sqlite", Winget: "SQLite.SQLite"},
	"jq":         {Pacman: "jq", Apt: "jq", Dnf: "jq", Brew: "jq", Winget: "jqlang.jq"},
	"rg":         {Pacman: "ripgrep", Apt: "ripgrep", Dnf: "ripgrep", Brew: "ripgrep", Winget: "BurntSushi.ripgrep.MSVC"},
	"git-lfs":    {Pacman: "git-lfs", Apt: "git-lfs", Dnf: "git-lfs", Brew: "git-lfs", Winget: "GitHub.GitLFS"},
	"python3":    {Pacman: "python", Apt: "python3", Dnf: "python3", Brew: "python", Winget: "Python.Python.3.12"},
	"node":       {Pacman: "nodejs", Apt: "nodejs", Dnf: "nodejs", Brew: "node", Winget: "OpenJS.NodeJS.LTS"},
	"ruby":       {Pacman: "ruby", Apt: "ruby-full", Dnf: "ruby", Brew: "ruby", Winget: "RubyInstallerTeam.Ruby"},
	"go":         {Pacman: "go", Apt: "golang-go", Dnf: "golang", Brew: "go", Winget: "GoLang.Go"},
	"rustc":      {Pacman: "rust", Apt: "rustc", Dnf: "rust", Brew: "rust", Winget: "Rustlang.Rust.MSVC"},
	"cargo":      {Pacman: "rust", Apt: "cargo", Dnf: "cargo", Brew: "rust", Winget: "Rustlang.Rust.MSVC"},
	"cmake":      {Pacman: "cmake", Apt: "cmake", Dnf: "cmake", Brew: "cmake", Winget: "Kitware.CMake"},
	"pkg-config": {Pacman: "pkgconf", Apt: "pkg-config", Dnf: "pkgconf-pkg-config", Brew: "pkg-config", Winget: "pkg-config"},
	"exiftool":   {Pacman: "perl-image-exiftool", Apt: "libimage-exiftool-perl", Dnf: "perl-Image-ExifTool", Brew: "exiftool", Winget: "OliverBetz.ExifTool"},
	"pandoc":     {Pacman: "pandoc", Apt: "pandoc", Dnf: "pandoc", Brew: "pandoc", Winget: "JohnMacFarlane.Pandoc"},
	"uv":         {Pacman: "uv", Apt: "uv", Dnf: "uv", Brew: "uv", Winget: "astral-sh.uv"},
	"mise":       {Pacman: "mise-bin", Apt: "mise", Dnf: "mise", Brew: "mise", Winget: "jdx.mise"},
	"ansible":    {Pacman: "ansible", Apt: "ansible", Dnf: "ansible", Brew: "ansible", Winget: "ansible"},
	"make":       {Pacman: "make", Apt: "make", Dnf: "make", Brew: "make", Winget: "GnuWin32.Make"},
	"clang":      {Pacman: "clang", Apt: "clang", Dnf: "clang", Brew: "llvm", Winget: "LLVM.LLVM"},
}

// PackageFor returns the package name for a tool under the given package manager,
// falling back to the tool name itself if unknown.
func PackageFor(tool, pkgMgr string) string {
	p, ok := catalog[tool]
	if !ok {
		return tool
	}
	var name string
	switch pkgMgr {
	case "pacman":
		name = p.Pacman
	case "apt":
		name = p.Apt
	case "dnf":
		name = p.Dnf
	case "brew":
		name = p.Brew
	case "winget":
		name = p.Winget
	}
	if name == "" {
		return tool
	}
	return name
}

// InstallCommand returns the single copy-pasteable install command for one or
// more missing tools on a machine with the given OS and package manager.
func InstallCommand(tools []string, osName, pkgMgr string) string {
	if len(tools) == 0 {
		return ""
	}
	if pkgMgr == "" {
		switch osName {
		case "darwin":
			pkgMgr = "brew"
		case "windows":
			pkgMgr = "winget"
		default:
			pkgMgr = "apt"
		}
	}
	seen := map[string]bool{}
	var pkgs []string
	var casks []string
	for _, t := range tools {
		pkg := PackageFor(t, pkgMgr)
		if seen[pkg] {
			continue
		}
		seen[pkg] = true
		if pkgMgr == "brew" && strings.HasPrefix(pkg, "--cask ") {
			casks = append(casks, strings.TrimPrefix(pkg, "--cask "))
		} else {
			pkgs = append(pkgs, pkg)
		}
	}
	switch pkgMgr {
	case "pacman":
		return "sudo pacman -S --needed " + strings.Join(pkgs, " ")
	case "apt":
		return "sudo apt install -y " + strings.Join(pkgs, " ")
	case "dnf":
		return "sudo dnf install -y " + strings.Join(pkgs, " ")
	case "brew":
		var parts []string
		if len(pkgs) > 0 {
			parts = append(parts, "brew install "+strings.Join(pkgs, " "))
		}
		if len(casks) > 0 {
			parts = append(parts, "brew install --cask "+strings.Join(casks, " "))
		}
		return strings.Join(parts, " && ")
	case "winget":
		var cmds []string
		for _, p := range pkgs {
			cmds = append(cmds, "winget install "+p)
		}
		return strings.Join(cmds, " && ")
	default:
		return fmt.Sprintf("install %s", strings.Join(pkgs, " "))
	}
}

// BrewPackages returns the Homebrew formulae (non-cask) and casks for the given tools.
func BrewPackages(tools []string) (formulae, casks []string) {
	seen := map[string]bool{}
	for _, t := range tools {
		pkg := PackageFor(t, "brew")
		if seen[pkg] {
			continue
		}
		seen[pkg] = true
		if strings.HasPrefix(pkg, "--cask ") {
			casks = append(casks, strings.TrimPrefix(pkg, "--cask "))
		} else {
			formulae = append(formulae, pkg)
		}
	}
	return formulae, casks
}

// Hint returns a short inline hint for a single missing tool on a machine.
func Hint(tool, osName, pkgMgr string) string {
	return InstallCommand([]string{tool}, osName, pkgMgr)
}
