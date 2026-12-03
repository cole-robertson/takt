package hook

import (
	"regexp"
	"strings"
)

// Agents told never to poll still wrote sleep loops around takt logs,
// takt status or a grep for a job's "takt: ... done" line. The hook denies
// such a loop, and says how to wait instead: takt wait, or the job as a
// background command whose end the harness reports. A loop that greps
// takt logs for a line partway through a running job (a server's ready
// line) is pointed at takt logs --until, with its pattern.

const kindPoll = "a polling loop"

var jobID = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// pollLoop is the finding for cmds when they are a loop (while, until,
// for) that sleeps and checks on a Takt job; nil otherwise.
func pollLoop(cmds []command) *Finding {
	var loop, sleeps, takt, status, logs, forLine bool
	id, line := "", ""
	for _, c := range cmds {
		w := c.texts()
		i := 0
		for i < len(w) && keywords[w[i]] {
			if w[i] == "while" || w[i] == "until" {
				loop = true
			}
			i++
		}
		if i < len(w) && w[i] == "for" {
			loop = true
		}
		if i >= len(w) {
			continue
		}
		prog := progName(w[i])
		switch prog {
		case "sleep":
			sleeps = true
		case "takt":
			if i+1 < len(w) && w[i+1] == "logs" {
				takt, logs = true, true
			}
			if i+1 < len(w) && w[i+1] == "status" {
				status = true // polling only when the loop looks for a job in it
			}
		case "grep", "egrep", "rg", "ag":
			done := false
			for _, a := range w[i+1:] {
				if strings.Contains(a, "takt:") {
					takt, done = true, true // a grep for a job's "takt: <id> done" line
				}
			}
			if !done && !forLine {
				line, forLine = grepPattern(prog, w[i+1:])
			}
		}
		for _, a := range w[i:] {
			if id == "" && jobID.MatchString(a) {
				id = a
			}
		}
	}
	if status && id != "" {
		takt = true
	}
	if !loop || !sleeps || !takt {
		return nil
	}
	f := &Finding{Kind: kindPoll, Poll: true, JobID: id}
	if logs && forLine {
		f.ForLine, f.Line = true, line
	}
	return f
}

// grepPattern reads a grep (prog, given args) that reads its input: the
// line it looks for, as a Go regular expression, and whether it looks for
// one at all (not -v, -c or -L, and not in a file). The pattern is ""
// when it can't be read.
func grepPattern(prog string, args []string) (string, bool) {
	var pats, files []string
	ext := prog == "egrep" || prog == "rg" || prog == "ag"
	fixed, fold := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			rest := args[i+1:]
			if len(pats) == 0 && len(rest) > 0 {
				pats, rest = rest[:1], rest[1:]
			}
			files = append(files, rest...)
			i = len(args)
		case a == "-e" || a == "--regexp":
			if i+1 < len(args) {
				i++
				pats = append(pats, args[i])
			}
		case strings.HasPrefix(a, "--regexp="):
			pats = append(pats, strings.TrimPrefix(a, "--regexp="))
		case a == "-m" || a == "-A" || a == "-B" || a == "-C" || a == "--max-count":
			i++
		case a == "--invert-match" || a == "--count" || a == "--files-without-match":
			return "", false
		case a == "--extended-regexp" || a == "--perl-regexp":
			ext = true
		case a == "--fixed-strings":
			fixed = true
		case a == "--ignore-case":
			fold = true
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for _, f := range a[1:] {
				switch f {
				case 'E', 'P':
					ext = true
				case 'F':
					fixed = true
				case 'i':
					fold = true
				case 'v', 'c', 'L':
					return "", false
				}
			}
			if strings.HasSuffix(a, "e") && i+1 < len(args) {
				i++ // -qe PATTERN
				pats = append(pats, args[i])
			}
		case len(pats) == 0:
			pats = append(pats, a)
		default:
			files = append(files, a)
		}
	}
	if len(files) > 0 {
		return "", false // it reads a file, not the job's log
	}
	if len(pats) != 1 || strings.ContainsAny(pats[0], "$`") {
		return "", true
	}
	p := pats[0]
	switch {
	case fixed:
		p = regexp.QuoteMeta(p)
	case !ext:
		p = basicToExtended(p)
	}
	if fold {
		p = "(?i)" + p
	}
	if _, err := regexp.Compile(p); err != nil {
		return "", true
	}
	return p, true
}

// basicOps are the characters a grep basic regular expression makes
// operators with a backslash, and the extended syntax without one.
const basicOps = "()|{}+?"

// basicToExtended turns a grep basic regular expression into the
// extended (Go) syntax.
func basicToExtended(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '\\' && i+1 < len(p) && strings.IndexByte(basicOps, p[i+1]) >= 0:
			b.WriteByte(p[i+1])
			i++
		case c == '\\' && i+1 < len(p):
			b.WriteByte(c)
			b.WriteByte(p[i+1])
			i++
		case strings.IndexByte(basicOps, c) >= 0:
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// pollReason is what the agent reads for a polling loop.
func pollReason(f *Finding) string {
	id := "<job id>"
	if f.JobID != "" {
		id = f.JobID
	}
	wait := "takt wait " + id
	if f.ForLine {
		pat := "<regex>"
		if f.Line != "" {
			pat = f.Line
		}
		return "Takt: this loop polls a Takt job's log for a line. To wait for that line while the job runs, run `takt logs " + id + " --until " + shellQuote(pat) + "`: " +
			"it prints the line as soon as one matches, and fails if the job ends first. To wait for the job to end instead, run `" + wait + "`. " +
			"Never wait with sleep."
	}
	return "Takt: this loop polls a Takt job. Wait for it instead: run `" + wait + "` (it blocks until the job ends and prints its result), " +
		"as a background command when it may outlast your shell tool's timeout; the harness tells you when it exits. " +
		"Don't read the job's log or its output file until then."
}

// shellQuote is s single-quoted for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
