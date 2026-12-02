package hook

import (
	"regexp"
	"strings"
)

// allowedLocally says whether one of the project's takt.yml local:
// patterns lets words (a heavy command, from its program on) run in the
// session. A pattern is the command's first words, then optionally globs
// for what it names: `go test` allows any go test, `bin/rails test
// test/models/**` allows bin/rails test when every other argument it is
// given matches test/models/** (and it names at least one, so the whole
// suite still goes to Takt). `*` stays within a folder, `**` doesn't.
func allowedLocally(words, patterns []string) bool {
	for _, p := range patterns {
		if matchLocal(words, p) {
			return true
		}
	}
	return false
}

func matchLocal(words []string, pattern string) bool {
	cmds := parse(pattern)
	if len(cmds) != 1 {
		return false
	}
	pw := cmds[0].texts()
	var prefix, globs []string
	for _, w := range pw {
		if len(globs) == 0 && !strings.ContainsAny(w, "*?") {
			prefix = append(prefix, w)
		} else {
			globs = append(globs, w)
		}
	}
	if len(prefix) == 0 || len(words) < len(prefix) {
		return false
	}
	for i, w := range prefix {
		got := words[i]
		if i == 0 {
			got, w = strings.TrimPrefix(got, "./"), strings.TrimPrefix(w, "./")
		}
		if got != w {
			return false
		}
	}
	if len(globs) == 0 {
		return true
	}
	var res []*regexp.Regexp
	for _, g := range globs {
		res = append(res, globRegexp(g))
	}
	named := 0
	for _, a := range words[len(prefix):] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		named++
		ok := false
		for _, re := range res {
			if re.MatchString(a) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return named > 0
}

// globRegexp turns a glob into a regexp: ** matches anything, * and ?
// stay within a folder. A trailing :line (test/x_test.rb:12) matches too.
func globRegexp(g string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch c := g[i]; c {
		case '*':
			if i+1 < len(g) && g[i+1] == '*' {
				b.WriteString(".*")
				i++
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString(`(:[0-9:-]+)?$`)
	return regexp.MustCompile(b.String())
}
