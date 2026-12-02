//go:build !windows

package systemdrun

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestMain makes this test binary a fake systemd-run when
// TAKT_FAKE_SYSTEMD_RUN names a version.
func TestMain(m *testing.M) {
	if v := os.Getenv("TAKT_FAKE_SYSTEMD_RUN"); v != "" {
		n, _ := strconv.Atoi(v)
		os.Exit(fakeSystemdRun(n, os.Args[1:]))
	}
	os.Exit(m.Run())
}

var (
	wholeVar = regexp.MustCompile(`^\$[A-Za-z_][A-Za-z0-9_]*$`)
	inWord   = regexp.MustCompile(`\$\$|\$\{[^}]*\}`)
)

// fakeSystemdRun is a systemd-run of the given version that does with a
// command line what that version does with it (src/run/run.c):
//
//   - --help names --expand-environment= from 254;
//   - a scope's words are expanded (by systemd-run) where
//     --expand-environment is on: never before 254, only when asked from
//     254 to 257, by default from 258;
//   - a service's words are expanded (by the manager) unless
//     --expand-environment=no.
//
// The expansion is what Takt's words can meet: "$VAR" as a whole word,
// "${VAR}" anywhere (to a mark the test sees), and "$$" as "$".
func fakeSystemdRun(version int, args []string) int {
	if len(args) > 0 && args[0] == "--help" {
		fmt.Println("systemd-run [OPTIONS...] COMMAND [ARGUMENTS...]")
		if version >= 254 {
			fmt.Println("     --expand-environment=BOOL    Control expansion of environment variables")
		}
		return 0
	}
	scope, expand := false, ""
	for len(args) > 0 && args[0] != "--" {
		switch a := args[0]; {
		case a == "--scope":
			scope = true
		case strings.HasPrefix(a, "--expand-environment="):
			if version < 254 {
				fmt.Fprintf(os.Stderr, "systemd-run: unrecognized option '%s'\n", a)
				return 1
			}
			expand = strings.TrimPrefix(a, "--expand-environment=")
		case a == "-p":
			args = args[1:]
		}
		args = args[1:]
	}
	args = args[1:]
	switch {
	case scope && version < 254:
		expand = "no"
	case expand == "" && scope && version >= 258:
		expand = "yes"
	case expand == "" && scope:
		expand = "no"
	case expand == "":
		expand = "yes"
	}
	if expand == "yes" {
		for i, w := range args[1:] {
			if wholeVar.MatchString(w) {
				args[i+1] = w[1:] + "-expanded-by-systemd"
				continue
			}
			args[i+1] = inWord.ReplaceAllStringFunc(w, func(m string) string {
				if m == "$$" {
					return "$"
				}
				return m[2:len(m)-1] + "-expanded-by-systemd"
			})
		}
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// installFake makes Help ask a fake systemd-run of version, whose path it
// returns.
func installFake(t *testing.T, version int) string {
	t.Helper()
	t.Setenv("TAKT_FAKE_SYSTEMD_RUN", strconv.Itoa(version))
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	oldHelp := Help
	Help = func() string {
		out, _ := exec.Command(bin, "--help").Output()
		return string(out)
	}
	Forget()
	t.Cleanup(func() { Help = oldHelp; Forget() })
	return bin
}

// The shell gets the job's command as written on every systemd: before
// 254 (no --expand-environment, a scope passed on as it is, a service
// expanded by the manager), 254 to 257 (a scope not expanded by default),
// 258 on (a scope expanded by default).
func TestCommandsReachTheProgramAsWritten(t *testing.T) {
	const cmd = `x=abcd; set -- one; echo "v=$TAKT_V ${TAKT_V} len=${#x} first=$1 a$$b $` + "`echo q`" + `" | sed "s/[0-9][0-9]*/N/g"`
	t.Setenv("TAKT_V", "shell")
	const want = "v=shell shell len=N first=one aNb $q\n"
	for _, v := range []int{249, 252, 253, 254, 255, 257, 258, 262} {
		bin := installFake(t, v)
		for _, kind := range []string{"scope", "service"} {
			argv := []string{"sh", "-c", cmd}
			var flags, words []string
			pre := []string{"--user", "--quiet", "--collect"}
			if kind == "scope" {
				pre = append(pre, "--scope")
				flags, words = Scope(argv)
			} else {
				flags, words = Service(argv)
			}
			args := append(append(append(pre, flags...), "--"), words...)
			out, err := exec.Command(bin, args...).CombinedOutput()
			if err != nil || string(out) != want {
				t.Errorf("systemd %d, %s %q: %q (%v), want %q", v, kind, args, out, err, want)
			}
		}
	}
	// What went wrong before: every "$" doubled for a 254 to 257 scope,
	// which passes "$$" on, and the shell reads it as its PID. And the
	// fake does expand, where systemd would.
	bin := installFake(t, 257)
	out, _ := exec.Command(bin, "--user", "--scope", "--", "sh", "-c", `echo home=$$TAKT_V`).Output()
	if !regexp.MustCompile(`^home=[0-9]+TAKT_V\n$`).Match(out) {
		t.Fatalf("257 scope, doubled: %q", out)
	}
	bin = installFake(t, 262)
	if out, _ := exec.Command(bin, "--user", "--scope", "--", "sh", "-c", `echo ${TAKT_V}`).Output(); string(out) != "TAKT_V-expanded-by-systemd\n" {
		t.Fatalf("262 scope, by default: %q", out)
	}
}

func TestNoExpandFlagFromHelp(t *testing.T) {
	installFake(t, 253)
	if f, w := Scope([]string{"sh", "-c", "echo $x"}); f != nil || !slices.Equal(w, []string{"sh", "-c", "echo $x"}) {
		t.Fatalf("253 scope: %q %q", f, w)
	}
	if f, w := Service([]string{"/a$b", "-c", "echo $x $$"}); f != nil || !slices.Equal(w, []string{"/a$b", "-c", "echo $$x $$$$"}) {
		t.Fatalf("253 service: %q %q", f, w)
	}
	installFake(t, 257)
	for _, run := range []func([]string) ([]string, []string){Scope, Service} {
		if f, w := run([]string{"sh", "-c", "echo $x"}); !slices.Equal(f, []string{"--expand-environment=no"}) || !slices.Equal(w, []string{"sh", "-c", "echo $x"}) {
			t.Fatalf("257: %q %q", f, w)
		}
	}
	// No systemd-run at all: nothing to pass, nothing escaped for a scope.
	old := Help
	Help = func() string { return "" }
	Forget()
	defer func() { Help = old; Forget() }()
	if f, w := Scope([]string{"echo", "$x"}); f != nil || strings.Join(w, " ") != "echo $x" {
		t.Fatalf("none: %q %q", f, w)
	}
}
