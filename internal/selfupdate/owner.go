package selfupdate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Manager is the package manager that owns a takt program.
type Manager string

const (
	Apt      Manager = "apt"      // dpkg owns it (Debian, Ubuntu)
	Dnf      Manager = "dnf"      // rpm owns it (Fedora, RHEL)
	Zypper   Manager = "zypper"   // rpm owns it, and zypper manages it (openSUSE)
	Pacman   Manager = "pacman"   // pacman owns it (Arch)
	Homebrew Manager = "homebrew" // it is in Homebrew's Cellar (a Mac)
)

// Owner is who installed a takt program: Manager is "" when no package
// manager owns it, so it replaces itself.
type Owner struct {
	Manager Manager
	Package string // the package that owns it: takt, or takt-bin from the AUR
	Path    string // the program, symbolic links resolved
}

// Packaged says whether a package manager owns the program.
func (o Owner) Packaged() bool { return o.Manager != "" }

// Runner runs the commands Takt asks a package manager. Tests replace it.
type Runner interface {
	// Output runs name with args and returns what it printed on stdout;
	// err is set when it failed or couldn't run.
	Output(ctx context.Context, env []string, name string, args ...string) (string, error)
	// Has says whether the program name is on PATH.
	Has(name string) bool
}

// System runs real commands.
type System struct{}

func (System) Output(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := lastLine(stderr.String()); msg != "" {
			return string(out), &commandError{err: err, msg: msg}
		}
	}
	return string(out), err
}

func (System) Has(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

type commandError struct {
	err error
	msg string
}

func (e *commandError) Error() string { return e.err.Error() + ": " + e.msg }
func (e *commandError) Unwrap() error { return e.err }

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// PackagedPath is where Takt's Linux packages (DEB, RPM, Arch, the AUR's
// takt-bin) put the program. Takt's own installers never write there.
const PackagedPath = "/usr/bin/takt"

// PackagedProgram says whether exe is a Linux package's program, without
// asking the package manager: a package's script runs takt while the
// package manager holds its database, and rpm, asked then, can wait on
// itself.
func PackagedProgram(exe string) (string, bool) {
	if runtime.GOOS != "linux" {
		return "", false
	}
	path := exe
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		path = p
	}
	return path, path == PackagedPath
}

// Detect says who installed the program exe on this OS.
func Detect(exe string, r Runner) Owner {
	return detect(runtime.GOOS, exe, r)
}

func detect(goos, exe string, r Runner) Owner {
	path := exe
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		path = p
	}
	o := Owner{Path: path}
	// Homebrew (on a Mac, or Linux's Homebrew) keeps each formula's files
	// in its Cellar and links them into its bin: the program resolves into
	// Cellar/takt/<version>.
	if strings.Contains(filepath.ToSlash(path), "/Cellar/takt/") {
		o.Manager, o.Package = Homebrew, "takt"
		return o
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	switch goos {
	case "linux":
		// Each database answers for the files it owns only, so a machine
		// with more than one (rpm on Debian, say) still finds the right one.
		if r.Has("dpkg-query") {
			if out, err := r.Output(ctx, nil, "dpkg-query", "-S", path); err == nil {
				if pkg, _, ok := strings.Cut(firstLine(out), ":"); ok {
					o.Manager, o.Package = Apt, strings.TrimSpace(pkg)
					return o
				}
			}
		}
		if r.Has("rpm") {
			if out, err := r.Output(ctx, nil, "rpm", "-qf", "--queryformat", "%{NAME}", path); err == nil && firstLine(out) != "" {
				o.Manager, o.Package = Dnf, firstLine(out)
				// openSUSE's rpm packages are zypper's to change; a machine
				// with dnf too uses dnf, as Fedora and RHEL do.
				if r.Has("zypper") && !r.Has("dnf") {
					o.Manager = Zypper
				}
				return o
			}
		}
		if r.Has("pacman") {
			if out, err := r.Output(ctx, nil, "pacman", "-Qqo", path); err == nil && firstLine(out) != "" {
				o.Manager, o.Package = Pacman, firstLine(out)
				return o
			}
		}
	}
	return o
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}
