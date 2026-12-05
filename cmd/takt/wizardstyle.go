package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

// How the installer's wizard looks: a ✓ line for each step it finishes, a
// little colour where a terminal shows it, and nothing said twice. The
// steps it runs (the services, the join, the agents) print their own
// progress for takt setup and takt join; the wizard holds those lines back
// and says each step once, in its own words (hush).

// style colours text, or leaves it plain: on a terminal, with NO_COLOR
// unset and a TERM that shows colour. Windows reads the wizard's closing
// words from a script, so it stays plain there.
type style struct{ on bool }

func styleFor(w io.Writer) style {
	f, ok := w.(*os.File)
	if !ok || runtime.GOOS == "windows" || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return style{}
	}
	st, err := f.Stat()
	return style{on: err == nil && st.Mode()&os.ModeCharDevice != 0}
}

func (s style) paint(code, text string) string {
	if !s.on || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s style) bold(text string) string  { return s.paint("1", text) }
func (s style) dim(text string) string   { return s.paint("2", text) }
func (s style) green(text string) string { return s.paint("32", text) }
func (s style) red(text string) string   { return s.paint("31", text) }

// done says a step finished.
func (w *wizard) done(format string, a ...any) {
	w.say("%s", w.st.green("✓")+" "+fmt.Sprintf(format, a...))
}

// failed says a step didn't.
func (w *wizard) failed(format string, a ...any) {
	w.say("%s", w.st.red("✗")+" "+fmt.Sprintf(format, a...))
}

// hush runs f with the progress lines Takt's steps print ("takt: ...")
// held back, on stdout and the wizard's own writer: the wizard says each
// step once, as it ends. Notes and everything else still show, notes dim.
// Errors go to stderr, which it leaves alone.
func (w *wizard) hush(f func()) {
	r, pw, err := os.Pipe()
	if err != nil {
		f()
		return
	}
	out, stdout := w.out, os.Stdout
	done := make(chan struct{})
	go func() {
		defer close(done)
		filterSteps(r, out, w.st)
	}()
	w.out, os.Stdout = pw, pw
	defer func() {
		w.out, os.Stdout = out, stdout
		pw.Close()
		<-done
		r.Close()
	}()
	f()
}

// filterSteps copies r to out without the lines of progress Takt's steps
// print, keeping notes and warnings.
func filterSteps(r io.Reader, out io.Writer, st style) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if keep, ok := stepLine(line); ok {
			if keep != "" {
				io.WriteString(out, "  "+st.dim(keep)+"\n")
			}
			continue
		}
		io.WriteString(out, line+"\n")
	}
}

// stepLine says whether line is one of Takt's own ("takt: ..."), and what
// of it to keep: a note or a warning, without the prefix; "" for progress.
func stepLine(line string) (keep string, ours bool) {
	rest, ok := strings.CutPrefix(line, "takt: ")
	if !ok {
		return "", false
	}
	for _, p := range []string{"note: ", "warning: "} {
		if n, ok := strings.CutPrefix(rest, p); ok && n != "" {
			return strings.ToUpper(n[:1]) + n[1:], true
		}
	}
	return "", true
}
