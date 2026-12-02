// Package systemdrun hands a command line to systemd-run so that the
// program gets every word exactly as written, "$" and all.
//
// What systemd-run does with "$VAR", "${VAR}" and "$$" in a command line
// depends on its version and the kind of unit:
//
//   - A scope (--scope): before 254 the words go to the program as they
//     are. From 254 systemd-run takes --expand-environment=, which is off
//     for scopes by default up to 257 (on a 254 to 257 machine "$$" stays
//     "$$", and the shell reads it as its PID) and on from 258, when
//     systemd-run expands the words itself against its own environment.
//   - A transient service: the service manager expands ExecStart= as it
//     starts it, "$$" being a literal "$", unless systemd-run (254 on)
//     is told --expand-environment=no, which it passes on as ExecStartEx=
//     with no-env-expand.
//
// So no escaping is right everywhere. Where systemd-run takes
// --expand-environment, Takt passes =no and the words as they are; where it
// doesn't, a scope never expands, and only a service's words get every "$"
// doubled.
package systemdrun

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Help is systemd-run --help's output (empty when it can't be run); tests
// replace it.
var Help = func() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "systemd-run", "--help").CombinedOutput()
	return string(out)
}

var noExpand struct {
	sync.Mutex
	known, ok bool
}

// TakesNoExpand says whether this machine's systemd-run takes
// --expand-environment= (systemd 254 on), asking it once.
func TakesNoExpand() bool {
	noExpand.Lock()
	defer noExpand.Unlock()
	if !noExpand.known {
		noExpand.ok = strings.Contains(Help(), "--expand-environment")
		noExpand.known = true
	}
	return noExpand.ok
}

// Forget drops what TakesNoExpand learned, for tests that replace Help.
func Forget() {
	noExpand.Lock()
	noExpand.known = false
	noExpand.Unlock()
}

// Scope returns systemd-run's flags and argv for running argv in a scope
// (--scope): the flags go before "--", argv after it, unchanged.
func Scope(argv []string) (flags, words []string) {
	if TakesNoExpand() {
		return []string{"--expand-environment=no"}, argv
	}
	return nil, argv // a scope before 254 never expands
}

// Service returns systemd-run's flags and argv for running argv as a
// transient service, so that its program gets argv as written.
func Service(argv []string) (flags, words []string) {
	if TakesNoExpand() {
		return []string{"--expand-environment=no"}, argv
	}
	words = make([]string, len(argv))
	for i, a := range argv {
		if i == 0 {
			words[i] = a // the program's path, which the manager doesn't expand
			continue
		}
		words[i] = strings.ReplaceAll(a, "$", "$$") // ExecStart='s literal "$"
	}
	return nil, words
}
