package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Apple's Command Line Tools on a Mac. A stock Mac's /usr/bin/git is a
// stub: run, it opens a dialog that asks someone at the screen to install
// the tools, and a job that runs git waits on that dialog or fails. So
// setting Takt up on a Mac installs them first, without the dialog, the
// way Apple's own softwareupdate does it for an administrator: a marker
// file makes softwareupdate list the tools, and it installs the newest.
// It needs an administrator once, the same sudo prompt the setup asks for.

// cltMarker makes softwareupdate offer the Command Line Tools.
const cltMarker = "/tmp/.com.apple.dt.CommandLineTools.installondemand.in-progress"

// commandLineToolsPresent says whether git here is real: the developer
// folder xcode-select points at (the Command Line Tools, or Xcode) has it.
// Anywhere but a Mac it has nothing to say.
func commandLineToolsPresent() bool {
	if runtime.GOOS != "darwin" {
		return true
	}
	out, err := exec.Command("xcode-select", "-p").Output()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(strings.TrimSpace(string(out)), "usr", "bin", "git"))
	return err == nil
}

// cltLabel picks the newest Command Line Tools from softwareupdate -l:
// "* Label: Command Line Tools for Xcode-16.0" (macOS 10.15 on), or
// "   * Command Line Tools (macOS ...) for Xcode-10.3" before. Betas only
// when nothing else is there; "" when it lists none.
func cltLabel(list string) string {
	best, bestBeta := "", ""
	for _, line := range strings.Split(list, "\n") {
		l, bullet := strings.CutPrefix(strings.TrimSpace(line), "* ") // the details under each have none
		l = strings.TrimPrefix(l, "Label: ")
		if !bullet || !strings.HasPrefix(l, "Command Line Tools") {
			continue
		}
		if strings.Contains(strings.ToLower(l), "beta") {
			if newerCLT(l, bestBeta) {
				bestBeta = l
			}
			continue
		}
		if newerCLT(l, best) {
			best = l
		}
	}
	if best == "" {
		return bestBeta
	}
	return best
}

// newerCLT says whether label a has a newer version than b ("" is oldest),
// by the version after its last dash.
func newerCLT(a, b string) bool {
	if b == "" {
		return true
	}
	va, vb := cltVersion(a), cltVersion(b)
	for i := 0; i < len(va) || i < len(vb); i++ {
		x, y := 0, 0
		if i < len(va) {
			x = va[i]
		}
		if i < len(vb) {
			y = vb[i]
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func cltVersion(label string) []int {
	v := label[strings.LastIndex(label, "-")+1:]
	var out []int
	for _, f := range strings.Split(v, ".") {
		n, err := strconv.Atoi(strings.TrimFunc(f, func(r rune) bool { return r < '0' || r > '9' }))
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}

// installCommandLineTools installs the newest Command Line Tools, as root,
// with no dialog.
func installCommandLineTools(out io.Writer) error {
	if f, err := os.Create(cltMarker); err == nil {
		f.Close()
	}
	defer os.Remove(cltMarker)
	list, err := exec.Command("softwareupdate", "-l").CombinedOutput()
	label := cltLabel(string(list))
	if label == "" {
		if err != nil {
			return fmt.Errorf("softwareupdate -l: %v", err)
		}
		return errors.New("softwareupdate offers no Command Line Tools here")
	}
	fmt.Fprintf(out, "takt: installing %s, which takes a few minutes...\n", label)
	var log bytes.Buffer
	cmd := exec.Command("softwareupdate", "-i", label)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("softwareupdate -i %q: %v: %s", label, err, lastLine(log.String()))
	}
	if !commandLineToolsPresent() {
		return fmt.Errorf("softwareupdate installed %s, but xcode-select still finds no git", label)
	}
	fmt.Fprintln(out, "takt: the Command Line Tools are in, so jobs here have git")
	return nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// cltManual is what someone runs on a Mac whose setup couldn't install the
// tools itself.
const cltManual = "sudo takt system command-line-tools on this Mac, or xcode-select --install at its screen"

// hasTTY says whether a terminal is there for sudo to ask on: it reads the
// password from /dev/tty, even when stdin is not one (the installer's
// wizard, answered by flags, reads /dev/null).
func hasTTY() bool {
	f, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// ensureCommandLineTools installs the Command Line Tools on a Mac that has
// none: here when this runs as root (the setup's own sudo), else through
// sudo once, which asks for the person's password on a terminal. Without
// a terminal sudo can't ask, and it says what to run instead.
func ensureCommandLineTools(out io.Writer, terminal bool) {
	if runtime.GOOS != "darwin" || commandLineToolsPresent() {
		return
	}
	if os.Geteuid() == 0 {
		if err := installCommandLineTools(out); err != nil {
			fmt.Fprintf(out, "takt: couldn't install Apple's Command Line Tools (%v), so jobs here have no git yet. Run %s.\n", err, cltManual)
		}
		return
	}
	exe, _ := os.Executable()
	if !terminal {
		// No one to ask: only a sudo that needs no password, and else
		// what to run, since the Mac runs no job until they are in.
		cmd := exec.Command("sudo", "-n", "--", exe, "system", "command-line-tools")
		cmd.Stdout = out
		if cmd.Run() != nil {
			fmt.Fprintln(out, cltNeeded)
		}
		return
	}
	fmt.Fprintln(out, "\nThis Mac has no Command Line Tools yet, and jobs need them for git. Takt installs them now: sudo asks for your password once.")
	cmd := exec.Command("sudo", "--", exe, "system", "command-line-tools")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, out
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(out, "takt: the Command Line Tools aren't installed (%v), so jobs here have no git yet. Run %s.\n", err, cltManual)
	}
}

// cltNeeded is what a Mac set up with no terminal to ask on says.
const cltNeeded = "\nThis Mac needs Apple's Command Line Tools before it runs jobs: jobs get their code with git, which comes with them. " +
	"Run xcode-select --install at its screen, or sudo takt system command-line-tools in a terminal there; it takes jobs once they are in."
