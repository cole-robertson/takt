package selfupdate

import (
	"fmt"
	"strings"
)

// Facts is what Decide decides from.
type Facts struct {
	Current string // the build that runs here
	Want    string // the coordinator's build
	Owner   Owner  // who installed the program
	// CanRun: this process may run the owner's package manager (root for
	// apt, dnf, zypper and pacman; the person, never root, for Homebrew).
	CanRun bool
	// Helper: a root helper runs the package manager for this worker (the
	// worker of a whole-machine Linux install runs as Takt's account, and
	// its service runs takt system repair as root before each start).
	Helper bool
	// Asked: Offered holds what the package manager offers, as it spells
	// the versions (0.2.0, 0.2.0-1, 1:0.2.0-1).
	Asked   bool
	Offered []string
	// HasKey: this build carries the key a release's checksums are signed
	// with (update-public-key.hex).
	HasKey bool
}

// Action is what a Plan does.
type Action int

const (
	Stay    Action = iota // nothing to do: it runs the coordinator's build or a newer release, or can't update at all (a development build)
	Query                 // ask the package manager what it offers (Facts.Offered), then decide again
	Install               // run Steps, the package manager's commands
	Ask                   // ask the root helper to run the package manager (WriteRequest)
	Replace               // replace the program with the coordinator's build (Verified: from its release)
	Blocked               // it can't update: Detail says why, Fix what someone can run
)

// Plan is how a machine follows its coordinator's build.
type Plan struct {
	Action Action
	Steps  [][]string // Install: the commands, in order
	Env    []string   // Install: their environment
	// Verified: Replace downloads the release's archive and checks it
	// against the release's signed checksums.txt; otherwise the build comes
	// from the coordinator over the worker's pinned link (a development
	// build, which has no release).
	Verified bool
	Detail   string // Blocked: why, in a sentence
	Fix      string // Blocked: a command someone can run to update it, "" if there is none
}

// BetaInstall adds the beta repository, which has the pre-releases, beside
// the stable one and installs the newest build from it.
const BetaInstall = "curl -fsSL https://takt.now/install | sh -s -- --beta"

// Decide is how a machine with f follows its coordinator's build.
func Decide(f Facts) Plan {
	if f.Want == "" || f.Want == f.Current || IsDevelopment(f.Current) {
		return Plan{Action: Stay}
	}
	if Compare(f.Want, f.Current) < 0 {
		// Only forwards: whoever updated this machine first meant to, and an
		// older coordinator would undo it and each update after it.
		return Plan{Action: Stay}
	}
	if f.Owner.Packaged() {
		return decidePackaged(f)
	}
	// Fastframe's rules for a program nothing else owns.
	if IsPrerelease(f.Want) && IsRelease(f.Current) && !IsPrerelease(f.Current) {
		return Plan{Action: Blocked, Detail: fmt.Sprintf("the coordinator runs the pre-release %s, and this machine, on the release %s, doesn't move to a pre-release on its own", f.Want, f.Current),
			Fix: "Run Takt's installer for " + f.Want + " here, or run a release on the coordinator."}
	}
	if !IsRelease(f.Want) {
		// A development build has no release to check it against: it comes
		// from the coordinator over the worker's pinned link, as it always has.
		return Plan{Action: Replace}
	}
	if !f.HasKey {
		return Plan{Action: Blocked, Detail: fmt.Sprintf("this build has no key to check the signature of release %s with, so it doesn't replace itself", f.Want),
			Fix: "Run Takt's installer for " + f.Want + " here."}
	}
	return Plan{Action: Replace, Verified: true}
}

func decidePackaged(f Facts) Plan {
	o := f.Owner
	if o.Manager == Nix {
		// Nothing Takt runs changes a store path: the machine's own
		// configuration names the build, so only its owner moves it.
		return Plan{Action: Blocked, Detail: fmt.Sprintf("Nix owns %s, and a build in the Nix store never changes: this machine stays on %s until its configuration brings %s", o.Path, f.Current, f.Want),
			Fix: "nix flake update takt, then rebuild this machine's configuration (nixos-rebuild switch, darwin-rebuild switch, or nix profile upgrade takt)"}
	}
	if o.Manager == Pacman && o.Package != "takt" {
		return Plan{Action: Blocked, Detail: fmt.Sprintf("%s from the AUR owns %s, and Takt never writes over a package's files: update %s with your AUR helper (the AUR has %s once it is released)", o.Package, o.Path, o.Package, f.Want)}
	}
	if o.Package != "takt" {
		return Plan{Action: Blocked, Detail: fmt.Sprintf("the package %s owns %s, and Takt never writes over a package's files: update it as you installed it", o.Package, o.Path)}
	}
	if !IsRelease(f.Want) {
		return Plan{Action: Blocked, Detail: fmt.Sprintf("the coordinator runs the development build %s, which no package repository has: %s owns %s, so this machine stays on %s", f.Want, managerName(o.Manager), o.Path, f.Current)}
	}
	if IsPrerelease(f.Want) && o.Manager == Homebrew {
		return Plan{Action: Blocked, Detail: fmt.Sprintf("the coordinator runs the pre-release %s, and pre-releases never go into the Homebrew tap: Homebrew owns %s, so this machine stays on %s", f.Want, o.Path, f.Current)}
	}
	if !f.CanRun {
		if f.Helper {
			return Plan{Action: Ask}
		}
		fix := manualFix(o.Manager, f.Want)
		if IsPrerelease(f.Want) {
			fix = BetaInstall // the beta repository first: the stable one never has it
		}
		return Plan{Action: Blocked, Detail: fmt.Sprintf("%s owns %s, and this worker can't run %s: it runs as you, not as root", managerName(o.Manager), o.Path, managerName(o.Manager)),
			Fix: fix}
	}
	if !f.Asked {
		return Plan{Action: Query}
	}
	match := ""
	for _, v := range f.Offered {
		if Upstream(v) == f.Want || (o.Manager == Homebrew && v == f.Want) {
			match = v
		}
	}
	if match == "" {
		offers := "nothing"
		if len(f.Offered) > 0 {
			offers = strings.Join(f.Offered, ", ")
		}
		p := Plan{Action: Blocked, Detail: fmt.Sprintf("%s doesn't offer takt %s yet (it offers %s); this machine stays on %s and tries again within the hour", managerName(o.Manager), f.Want, offers, f.Current)}
		if IsPrerelease(f.Want) {
			// A pre-release is only in the beta repository, which a machine
			// reads once someone added it: the stable one never has it.
			return Plan{Action: Blocked, Detail: fmt.Sprintf("the coordinator runs the pre-release %s, which only the beta repository has, and %s offers %s here: this machine stays on %s", f.Want, managerName(o.Manager), offers, f.Current),
				Fix: BetaInstall}
		}
		return p
	}
	return Plan{Action: Install, Steps: installSteps(o.Manager, match), Env: installEnv(o.Manager)}
}

func installSteps(m Manager, match string) [][]string {
	switch m {
	case Apt:
		return [][]string{{"apt-get", "install", "-y", "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold", "takt=" + match}}
	case Dnf:
		return [][]string{{"dnf", "install", "-y", "takt-" + match}}
	case Zypper:
		return [][]string{{"zypper", "--non-interactive", "install", "takt-" + match}}
	case Pacman:
		return [][]string{{"pacman", "-S", "--noconfirm", "takt"}}
	case Homebrew:
		return [][]string{{"brew", "upgrade", "takt"}}
	}
	return nil
}

func installEnv(m Manager) []string {
	switch m {
	case Apt:
		return []string{"DEBIAN_FRONTEND=noninteractive"}
	case Homebrew:
		return []string{"HOMEBREW_NO_INSTALL_CLEANUP=1", "HOMEBREW_NO_ENV_HINTS=1"}
	}
	return nil
}

// manualFix is the command someone runs to give this machine want.
func manualFix(m Manager, want string) string {
	v := PackageVersion(want)
	switch m {
	case Apt:
		return "sudo apt-get update && sudo apt-get install takt=" + v
	case Dnf:
		return "sudo dnf install takt-" + v
	case Zypper:
		return "sudo zypper --non-interactive install takt-" + v
	case Pacman:
		return "sudo pacman -Syu"
	case Homebrew:
		return "brew upgrade takt"
	}
	return ""
}

func managerName(m Manager) string {
	if m == Homebrew {
		return "Homebrew"
	}
	if m == Nix {
		return "Nix"
	}
	return string(m)
}
