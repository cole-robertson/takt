package hook

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A command that runs a script (bash shots.sh, ./watch.sh, node shot.mjs,
// python3 render.py) hides what it starts from a check of its words. The
// hook reads a local script of up to maxScriptBytes, or the heredoc the
// same command line wrote it from, and classifies what it runs: a shell
// script with the same walker, a JavaScript or Python one by whether it
// launches a browser. Whatever it can't read, it lets through.

const maxScriptBytes = 64 << 10

// note keeps what c changes for the commands after it on the line: the
// directory (cd), variables it sets, and files it writes from a heredoc
// (cat > run.sh <<EOF, tee run.sh <<EOF).
func (k *checker) note(c command) {
	w := c.texts()
	if len(w) == 0 {
		return
	}
	switch {
	case w[0] == "cd":
		target := "~"
		if len(w) > 1 {
			target = w[1]
		}
		k.cdAt = ""
		if d := k.resolve(target); filepath.IsAbs(d) {
			k.dir, k.cdAt = d, d
		}
		if len(c.words) > 1 {
			k.cdTyped = c.src[c.words[1].start:c.words[1].end]
		} else {
			k.cdTyped = "~"
		}
	case w[0] == "export" || assignment.MatchString(w[0]):
		args := w
		if w[0] == "export" {
			args = w[1:]
		}
		for _, a := range args {
			if !assignment.MatchString(a) {
				return // VAR=x cmd: for cmd alone
			}
		}
		for _, a := range args {
			name, val, _ := strings.Cut(a, "=")
			if v, ok := k.expand(val); ok {
				k.vars[name] = v
			}
			if !slices.Contains(k.exported, name) {
				k.exported = append(k.exported, name)
			}
		}
	}
	if len(c.heredocs) == 0 {
		return
	}
	switch progName(w[0]) {
	case "cat":
		if c.out != "" {
			k.wrote(c.out, c.heredocs[0])
		}
	case "tee":
		for _, f := range positional(w[1:]) {
			k.wrote(f, c.heredocs[0])
		}
	}
}

func (k *checker) wrote(file, body string) {
	if p := k.resolve(file); p != "" {
		k.written[p] = body
	}
}

var varRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// expand replaces $NAME, ${NAME} and a leading ~ in s with what the line
// set (or HOME); ok is false when s refers to anything it can't know.
func (k *checker) expand(s string) (string, bool) {
	if strings.Contains(s, "$(") || strings.Contains(s, "`") {
		return "", false
	}
	if s == "~" || strings.HasPrefix(s, "~/") {
		s = "$HOME" + s[1:]
	}
	ok := true
	s = varRef.ReplaceAllStringFunc(s, func(ref string) string {
		name := strings.Trim(ref, "${}")
		if v, set := k.vars[name]; set {
			return v
		}
		if name == "HOME" {
			if h, err := os.UserHomeDir(); err == nil {
				return h
			}
		}
		ok = false
		return ""
	})
	return s, ok && !strings.Contains(s, "$")
}

// resolve is the file p names, from the line's directory; "" when it
// can't tell.
func (k *checker) resolve(p string) string {
	p, ok := k.expand(p)
	if !ok || p == "" {
		return ""
	}
	if filepath.IsAbs(p) || k.dir == "" {
		return filepath.Clean(p) // relative with no directory: only what the line wrote
	}
	return filepath.Join(k.dir, p)
}

// load is the script at p: written earlier on the line, else read from
// disk when it is a small regular file.
func (k *checker) load(p string) (string, bool) {
	p = k.resolve(p)
	if p == "" {
		return "", false
	}
	if body, ok := k.written[p]; ok {
		return body, true
	}
	if !filepath.IsAbs(p) {
		return "", false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxScriptBytes {
		return "", false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	return string(b), true
}

// scriptOf is what the script that prog (as typed, word) runs starts:
// node shot.mjs, python3 render.py, or ./watch.sh run by its path.
func (k *checker) scriptOf(prog, word string, args []string, depth int) (kind, what string) {
	switch prog {
	case "node", "deno", "bun":
		p := positional(args)
		if len(p) > 0 && (p[0] == "run" && prog != "node") {
			p = p[1:]
		}
		if len(p) > 0 && scriptLang(p[0], "") == "js" {
			return k.scriptKind(p[0], "js", depth)
		}
		return "", ""
	case "python", "python3":
		if p := positional(args); len(p) > 0 && scriptLang(p[0], "") == "py" {
			return k.scriptKind(p[0], "py", depth)
		}
		return "", ""
	}
	if !strings.Contains(word, "/") {
		return "", "" // a program on the PATH
	}
	return k.scriptKind(word, "", depth)
}

// scriptKind reads the script at file and says what it starts; lang is
// "sh", "js" or "py" when the command says, else the file's extension or
// #! line decides.
func (k *checker) scriptKind(file, lang string, depth int) (kind, what string) {
	body, ok := k.load(file)
	if !ok {
		return "", ""
	}
	if lang == "" {
		lang = scriptLang(file, body)
	}
	switch lang {
	case "sh":
		if strings.Contains(body, "takt run") || strings.Contains(body, "takt submit") {
			return "", "" // a project script that sends its work to Takt itself
		}
		sub := k.clone()
		if f := sub.check(body, "", depth+1); f != nil {
			return f.Kind, f.What
		}
	case "js", "py":
		if launchesBrowser(body) {
			return kindBrowser, path.Base(filepath.ToSlash(file))
		}
	}
	return "", ""
}

// clone is a checker for a script: its cd and variables stay its own.
func (k *checker) clone() *checker {
	c := *k
	c.exported = slices.Clone(k.exported)
	c.vars = make(map[string]string, len(k.vars))
	for n, v := range k.vars {
		c.vars[n] = v
	}
	return &c
}

// scriptLang is a script's language by its extension, else its #! line.
func scriptLang(file, body string) string {
	switch strings.ToLower(path.Ext(file)) {
	case ".sh", ".bash", ".zsh":
		return "sh"
	case ".js", ".mjs", ".cjs", ".ts", ".mts":
		return "js"
	case ".py":
		return "py"
	}
	line, _, _ := strings.Cut(body, "\n")
	if !strings.HasPrefix(line, "#!") {
		return ""
	}
	interp := strings.Fields(strings.TrimPrefix(line, "#!"))
	if len(interp) == 0 {
		return ""
	}
	name := path.Base(interp[0])
	if name == "env" {
		name = "" // #!/usr/bin/env bash, #!/usr/bin/env -S node --flag
		for _, a := range interp[1:] {
			if !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") {
				name = path.Base(a)
				break
			}
		}
	}
	switch {
	case shells[name]:
		return "sh"
	case name == "node" || name == "deno" || name == "bun":
		return "js"
	case strings.HasPrefix(name, "python"):
		return "py"
	}
	return ""
}

var (
	browserLibrary = regexp.MustCompile(`\b(playwright|puppeteer|pyppeteer|selenium)\b`)
	browserLaunch  = regexp.MustCompile(`\.launch(PersistentContext)?\s*\(|webdriver\.(Chrome|Firefox|Edge)\s*\(`)
	browserSpawn   = regexp.MustCompile(`(spawn|spawnSync|exec|execSync|execFile|execFileSync|Popen|run|call|check_call|check_output)\s*\(\s*\[?\s*['"](chromium|chromium-browser|google-chrome|google-chrome-stable|chrome-headless-shell|firefox)\b`)
)

// launchesBrowser says whether a JavaScript or Python script starts a
// browser: Playwright, Puppeteer or Selenium launching one, or the
// browser's own program.
func launchesBrowser(body string) bool {
	return (browserLibrary.MatchString(body) && browserLaunch.MatchString(body)) || browserSpawn.MatchString(body)
}
