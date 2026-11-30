package worker

import (
	"io"
	"strings"
	"sync"
)

// lockedWriter serializes writes from several goroutines.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// winCommandLine turns a job's command into a cmd.exe command line. `takt
// run -- cargo build --release` arrives as single-quoted words for a POSIX
// shell; those are re-quoted the Windows way. A command given as one string
// (`takt run -- "cargo build && cargo test"`, or over MCP) goes as it is.
func winCommandLine(command string) string {
	argv, ok := splitQuotedWords(command)
	if !ok {
		return command
	}
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = winQuoteArg(a)
	}
	return strings.Join(q, " ")
}

// splitQuotedWords parses exactly what joinCommandArgs writes: words in
// single quotes, separated by one space, with '\” for a quote.
func splitQuotedWords(s string) ([]string, bool) {
	if !strings.HasPrefix(s, "'") {
		return nil, false
	}
	var words []string
	var cur strings.Builder
	i := 0
	for i < len(s) {
		if s[i] != '\'' {
			return nil, false
		}
		end := strings.IndexByte(s[i+1:], '\'')
		if end < 0 {
			return nil, false
		}
		cur.WriteString(s[i+1 : i+1+end])
		i += end + 2
		if strings.HasPrefix(s[i:], `\''`) {
			cur.WriteByte('\'')
			i += 2 // onto the quote that reopens the word
			continue
		}
		words = append(words, cur.String())
		cur.Reset()
		if i == len(s) {
			return words, true
		}
		if s[i] != ' ' {
			return nil, false
		}
		i++
	}
	return nil, false
}

// winQuoteArg quotes one argument for a Windows command line: the C
// runtime's rules for quotes and backslashes, and quotes around anything
// cmd.exe would read as its own.
func winQuoteArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"&|<>^()%!,;=") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, c := range s {
		switch c {
		case '\\':
			slashes++
			continue
		case '"':
			b.WriteString(strings.Repeat(`\`, 2*slashes+1))
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
		}
		slashes = 0
		b.WriteRune(c)
	}
	b.WriteString(strings.Repeat(`\`, 2*slashes))
	b.WriteByte('"')
	return b.String()
}
