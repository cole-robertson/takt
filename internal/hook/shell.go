package hook

import "strings"

// A small reader for the shell commands coding agents write: enough to
// split a command line into simple commands (at ; & && || | and newlines),
// unquote their words, and keep heredoc bodies, so each command can be
// looked at on its own. It is not a shell: anything it can't follow ends
// up as words that match nothing, so the hook lets it through.

// word is one word of a command: its unquoted text and where it sits in
// the source, so a suggestion can repeat it exactly as it was typed.
type word struct {
	text       string
	start, end int
}

// command is one simple command: its words, the source it came from, and
// the bodies of the heredocs it reads.
type command struct {
	src      string
	words    []word
	heredocs []string
	out      string // the file its output goes to (> file), "" for none
}

// raw is the command as typed from its i-th word to its last.
func (c command) raw(i int) string {
	if i >= len(c.words) {
		return ""
	}
	return strings.TrimSpace(c.src[c.words[i].start:c.words[len(c.words)-1].end])
}

func (c command) texts() []string {
	out := make([]string, len(c.words))
	for i, w := range c.words {
		out[i] = w.text
	}
	return out
}

// parse splits src into simple commands.
func parse(src string) []command {
	var (
		cmds    []command
		cur     command
		pending []string // heredoc delimiters waiting for the end of the line
		strip   []bool
	)
	cur.src = src
	flush := func() {
		if len(cur.words) > 0 || len(cur.heredocs) > 0 {
			cmds = append(cmds, cur)
		}
		cur = command{src: src}
	}
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == '\n':
			i++
			// Heredoc bodies start on the next line; they belong to the
			// command that opened them, which may already be flushed.
			for k, delim := range pending {
				body, next := readHeredoc(src, i, delim, strip[k])
				i = next
				if len(cur.words) > 0 {
					cur.heredocs = append(cur.heredocs, body)
				} else if len(cmds) > 0 {
					cmds[len(cmds)-1].heredocs = append(cmds[len(cmds)-1].heredocs, body)
				}
			}
			pending, strip = nil, nil
			flush()
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '\\' && i+1 < len(src) && src[i+1] == '\n':
			i += 2 // a continued line
		case c == '#' && (i == 0 || isSpace(src[i-1])):
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == ';' || c == '|' || c == '(' || c == ')':
			i++
			if i < len(src) && (src[i] == '|' || src[i] == '&' || src[i] == ';') {
				i++
			}
			flush()
		case c == '&':
			i++
			if i < len(src) && src[i] == '&' {
				i++
			} else if i < len(src) && src[i] == '>' { // &> file
				i = skipRedirectTarget(src, i+1)
				continue
			}
			flush()
		case c == '<' && strings.HasPrefix(src[i:], "<<<"):
			i = skipRedirectTarget(src, i+3)
		case c == '<' && strings.HasPrefix(src[i:], "<<"):
			i += 2
			dash := i < len(src) && src[i] == '-'
			if dash {
				i++
			}
			for i < len(src) && isSpace(src[i]) {
				i++
			}
			w, next := readWord(src, i)
			i = next
			pending = append(pending, w.text)
			strip = append(strip, dash)
		case c == '<' || c == '>':
			i++
			dup := false // >&2: a descriptor, not a file
			for i < len(src) && (src[i] == '>' || src[i] == '&' || src[i] == '|') {
				dup = dup || src[i] == '&'
				i++
			}
			for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
				i++
			}
			w, next := readWord(src, i)
			if c == '>' && !dup {
				cur.out = w.text // cat > run.sh <<EOF writes the heredoc there
			}
			i = next
		default:
			// A file-descriptor redirection like 2>&1 or 2>/dev/null.
			if c >= '0' && c <= '9' && i+1 < len(src) && (src[i+1] == '>' || src[i+1] == '<') {
				i++
				continue
			}
			w, next := readWord(src, i)
			if next == i { // can't read it: step over, never loop
				i++
				continue
			}
			cur.words = append(cur.words, w)
			i = next
		}
	}
	flush() // a heredoc with no newline after it has no body to read
	return cmds
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func isOperator(c byte) bool {
	return c == ';' || c == '|' || c == '&' || c == '<' || c == '>' || c == '(' || c == ')' || isSpace(c)
}

// readWord reads one word starting at i, unquoting it.
func readWord(src string, i int) (word, int) {
	start := i
	var b strings.Builder
	for i < len(src) && !isOperator(src[i]) {
		switch c := src[i]; c {
		case '\'':
			j := strings.IndexByte(src[i+1:], '\'')
			if j < 0 {
				b.WriteString(src[i+1:])
				i = len(src)
				continue
			}
			b.WriteString(src[i+1 : i+1+j])
			i += j + 2
		case '"':
			i++
			for i < len(src) && src[i] != '"' {
				if src[i] == '\\' && i+1 < len(src) && strings.IndexByte(`"\$`+"`", src[i+1]) >= 0 {
					i++
				} else if src[i] == '$' && i+1 < len(src) && src[i+1] == '(' {
					j := matchParen(src, i+1)
					b.WriteString(src[i:j])
					i = j
					continue
				}
				b.WriteByte(src[i])
				i++
			}
			i++
		case '\\':
			if i+1 < len(src) {
				b.WriteByte(src[i+1])
			}
			i += 2
		case '$':
			if i+1 < len(src) && src[i+1] == '\'' {
				// ANSI-C quoting, $'...': a backslash escapes the next
				// character, a quote included.
				i += 2
				for i < len(src) && src[i] != '\'' {
					if src[i] == '\\' && i+1 < len(src) {
						i++
					}
					b.WriteByte(src[i])
					i++
				}
				i++
				continue
			}
			if i+1 < len(src) && src[i+1] == '(' {
				j := matchParen(src, i+1)
				b.WriteString(src[i:j])
				i = j
				continue
			}
			b.WriteByte(c)
			i++
		case '`':
			j := strings.IndexByte(src[i+1:], '`')
			if j < 0 {
				j = len(src) - i - 1
			} else {
				j++
			}
			b.WriteString(src[i : i+1+j])
			i += j + 1
		default:
			b.WriteByte(c)
			i++
		}
	}
	if i > len(src) {
		i = len(src)
	}
	return word{text: b.String(), start: start, end: i}, i
}

// matchParen returns the index just past the ) matching the ( at i.
func matchParen(src string, i int) int {
	depth := 0
	for ; i < len(src); i++ {
		switch src[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(src)
}

func skipRedirectTarget(src string, i int) int {
	for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	_, next := readWord(src, i)
	return next
}

// readHeredoc reads lines from i until delim, returning the body and
// where the line after the delimiter starts.
func readHeredoc(src string, i int, delim string, stripTabs bool) (string, int) {
	var body strings.Builder
	for i < len(src) {
		end := strings.IndexByte(src[i:], '\n')
		line, next := src[i:], len(src)
		if end >= 0 {
			line, next = src[i:i+end], i+end+1
		}
		check := line
		if stripTabs {
			check = strings.TrimLeft(line, "\t")
		}
		if check == delim {
			return body.String(), next
		}
		body.WriteString(line)
		body.WriteByte('\n')
		i = next
	}
	return body.String(), i
}
