package coord

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"takt.now/takt/internal/model"
)

// normalizeKind names a job submitted without a name, for its sizing
// history and the dashboard: the first command that does the work, and its
// subcommand when it has one ("go test", "bin/rails test"). Shell wrappers
// (sh -c, bash script.sh), setup statements (cd, export), variable
// assignments and wrappers like env or timeout don't count.
func normalizeKind(cmd string) string {
	for _, stmt := range statementSep.Split(unwrapShell(strings.TrimSpace(cmd)), -1) {
		words := strings.Fields(stmt)
		for len(words) > 0 {
			w := words[0]
			if n, ok := wrappers[w]; ok && len(words) > n+1 {
				words = words[n+1:]
			} else if strings.Contains(w, "=") || shells[w] {
				words = words[1:]
			} else {
				break
			}
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:] // the flags of what was dropped
			}
		}
		if len(words) == 0 || setup[words[0]] {
			continue
		}
		name := commandName(words[0])
		if name == "" {
			continue
		}
		if len(words) > 1 && subcommand.MatchString(words[1]) {
			return name + " " + words[1]
		}
		return name
	}
	return "job"
}

var (
	statementSep = regexp.MustCompile(`\s*(?:&&|\|\||;)\s*`)
	subcommand   = regexp.MustCompile(`^[a-z][a-z0-9:_-]*$`)
	// shells run what follows them: a script, or the -c string unwrapShell opens.
	shells = map[string]bool{"sh": true, "bash": true, "zsh": true}
	// wrappers run the command after them, past this many arguments of their own.
	wrappers = map[string]int{"env": 0, "nohup": 0, "nice": 0, "time": 0, "exec": 0, "timeout": 1}
	// setup statements prepare the shell; the work comes after them.
	setup = map[string]bool{"cd": true, "export": true, "set": true, "source": true, ".": true, "ulimit": true, "unset": true, "mkdir": true, "rm": true, "true": true}
)

// unwrapShell opens `sh -c '...'` and its kin (bash -lc, zsh -c) to the
// script inside.
func unwrapShell(s string) string {
	words := strings.Fields(s)
	if len(words) < 3 || !shells[words[0]] || !strings.HasPrefix(words[1], "-") || !strings.Contains(words[1], "c") {
		return s
	}
	inner := strings.TrimSpace(s[strings.Index(s, words[1])+len(words[1]):])
	if len(inner) >= 2 && (inner[0] == '\'' || inner[0] == '"') && inner[len(inner)-1] == inner[0] {
		inner = inner[1 : len(inner)-1]
	}
	return inner
}

// commandName is how a command reads in a name: bin/ and script/ paths as
// they are (they say which project tool it is), other paths by their file,
// and "" for what isn't a plain command ($(...), quotes, redirections).
func commandName(w string) string {
	if w == "" || strings.ContainsAny(w, "$(){}|><;&`'\"") {
		return ""
	}
	w = strings.TrimPrefix(w, "./")
	if strings.HasPrefix(w, "bin/") || strings.HasPrefix(w, "script/") {
		return w
	}
	return filepath.Base(w)
}

// jobFamily is what j runs and needs, for sizing it from its project's
// similar jobs while its own name has no history: its command as
// normalizeKind reads it, and its features ("bin/rails test +browser").
func jobFamily(j model.Job) string {
	fam := normalizeKind(j.Command)
	if fam == "job" {
		return "" // nothing to go by
	}
	feats := slices.Sorted(slices.Values(j.Needs.Features))
	for _, f := range slices.Compact(feats) {
		fam += " +" + f
	}
	return fam
}
