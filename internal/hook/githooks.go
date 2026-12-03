package hook

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// git commit runs the repository's pre-commit hook in the agent's session,
// and a pre-commit hook can run the whole test suite: the command the hook
// sees is only `git commit`. So for the git commands that run a hook
// (commit, merge, rebase --continue, am, push) the hook reads what the
// repository's hook would run: the hook file in core.hooksPath or the
// common .git/hooks (worktrees included), and the configuration of the
// hook managers it hands over to (Lefthook, Overcommit, Husky, the
// pre-commit framework). Each command it finds is classified like a typed
// one. Anything it can't read, it lets through.

// gitHookTimeout bounds the one git call that finds the hooks.
const gitHookTimeout = 2 * time.Second

// gitHookCall is the git command, the hook it runs, and the same command
// with that hook skipped.
type gitHookCall struct {
	hook  string
	verb  string // the subcommand: commit, merge, rebase, am, push
	first int    // the command's first word after any shell keyword
	retry string
	dir   string // where git was run, "" when unknown
	hooks string // core.hooksPath from the command line, "" for the repository's
}

// gitHooks is what the hooks c (a git command, its program at word i)
// runs, or nil when they start nothing heavy or can't be read.
func (k *checker) gitHooks(c command, i, start int, env []string, depth int) *Finding {
	call, ok := k.gitCall(c, i, start, env)
	if !ok {
		return nil
	}
	top, hooksDir, ok := repositoryHooks(call.dir)
	if !ok {
		return nil
	}
	if call.hooks != "" {
		hooksDir = call.hooks
		if !filepath.IsAbs(hooksDir) {
			hooksDir = filepath.Join(top, hooksDir)
		}
	}
	runs := hookCommands(top, hooksDir, call.hook, append(append([]string(nil), env...), k.envList()...))
	for _, run := range runs {
		sub := k.clone()
		sub.dir, sub.cdTyped, sub.cdAt, sub.exported = run.dir, "", "", nil
		f := sub.check(run.src, "", depth+1)
		if f == nil || f.Poll {
			continue
		}
		g := &Finding{Kind: f.Kind, Run: f.Run, Env: f.Env, What: call.hook + " checks", GitHook: call.hook, GitRetry: call.retry, GitVerb: call.verb, At: top}
		g.Checks, g.Writes = hookChecks(top, runs)
		if !sameDir(top, k.dir) {
			g.Dir = top
		}
		if depth == 0 {
			g.Start, g.End = c.words[call.first].start, c.words[len(c.words)-1].end
			g.RunAt = g.Start
		}
		return g
	}
	return nil
}

// maxInlineHook is the longest hook script Takt hands a job inline.
const maxInlineHook = 2048

// hookChecks makes what the hook runs into one command a Takt job runs
// from the top of a snapshot of the repository: the hook manager's
// commands joined with &&, a hook script the repository holds by its
// path, or a short shell script in .git/hooks inline. "" when it can't
// (a long script, one in another language, one that reads where it is).
// writes says one of them changes the working tree (a formatter that
// fixes files, lint-staged): then the job runs --here, in the checkout.
func hookChecks(top string, runs []hookRun) (checks string, writes bool) {
	var managed, husky []hookRun
	for _, r := range runs {
		switch r.kind {
		case "manager":
			managed = append(managed, r)
		case "husky":
			husky = append(husky, r)
		}
	}
	for _, r := range runs {
		if writesTree(r.src) {
			writes = true
		}
	}
	switch {
	case len(managed) > 0:
		var parts []string
		for _, r := range managed {
			if strings.ContainsAny(r.src, "\n") {
				return "", writes
			}
			cmd := strings.TrimSpace(r.src)
			if !sameDir(r.dir, top) {
				rel, err := filepath.Rel(top, r.dir)
				if err != nil || strings.HasPrefix(rel, "..") {
					return "", writes
				}
				cmd = "(cd " + shellWord(filepath.ToSlash(rel)) + " && " + cmd + ")"
			} else if strings.ContainsAny(cmd, ";|&") {
				cmd = "(" + cmd + ")"
			}
			parts = append(parts, cmd)
		}
		return strings.Join(parts, " && "), writes
	case len(husky) > 0:
		return inRepo(top, husky[0].path), writes
	case len(runs) > 0 && runs[0].kind == "file":
		if p := inRepo(top, runs[0].path); p != "" {
			return p, writes
		}
		return inlineHook(runs[0].src), writes
	}
	return "", writes
}

// inRepo is path from top, run as a script, when the repository holds it
// (not in .git, which a job's snapshot leaves out); "" otherwise.
func inRepo(top, path string) string {
	rel, err := filepath.Rel(top, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.HasPrefix(filepath.ToSlash(rel), ".git/") {
		return ""
	}
	return "sh " + shellWord(filepath.ToSlash(rel))
}

// inlineHook is a short shell hook script as sh -c '...', or "".
func inlineHook(body string) string {
	shell := "sh"
	if line, rest, found := strings.Cut(body, "\n"); strings.HasPrefix(line, "#!") {
		switch lang := scriptLang("", line+"\n"); {
		case lang != "sh":
			return ""
		case strings.Contains(line, "bash"):
			shell = "bash"
		}
		if found {
			body = rest
		} else {
			body = ""
		}
	}
	body = strings.TrimSpace(body)
	if body == "" || len(body) > maxInlineHook || strings.Contains(body, "$0") || strings.Contains(body, "${0") || strings.Contains(body, "GIT_") || strings.Contains(body, "BASH_SOURCE") {
		return ""
	}
	return shell + " -c " + shellQuote(body)
}

// fixes matches a command that changes the files it checks.
var fixes = regexp.MustCompile(`(^|\s)(--fix|--write|--autocorrect|--autocorrect-all|-a|-A|-w|--in-place|-i|--apply)(\s|$)|\blint-staged\b|\bgit\s+(add|commit|stash)\b|\b(cargo|dart|mix|terraform|go|deno|swift)\s+fmt\b|\bruff\s+format\b|\bgofumpt\b|\bgoimports\b|\brustfmt\b|\bblack\b|\bisort\b|\bautopep8\b|\bswiftformat\b|\bmix\s+format\b`)

// checkOnly matches the flag that makes a formatter only check.
var checkOnly = regexp.MustCompile(`(^|\s)(--check|--check-formatted|--lint|--diff|-l|--list-different|--dry-run)(\s|$)`)

// writesTree says whether a hook's command changes the working tree.
func writesTree(src string) bool {
	for _, c := range parse(src) {
		line := strings.Join(c.texts(), " ")
		if fixes.MatchString(line) && !checkOnly.MatchString(line) {
			return true
		}
	}
	return false
}

// gitCall reads a git command line: where it runs (-C), a hooks path set
// on it (-c core.hooksPath=...), and which hook its subcommand runs. ok is
// false for a command that runs no hook, or skips them.
func (k *checker) gitCall(c command, i, start int, env []string) (call gitHookCall, ok bool) {
	w := c.texts()
	call.dir = k.dir
	j := i + 1
	gitWord := i
	for call.first < start && keywords[w[call.first]] {
		call.first++
	}
	for j < len(w) && strings.HasPrefix(w[j], "-") {
		a := w[j]
		switch {
		case a == "-C" && j+1 < len(w):
			d := k.resolveFrom(call.dir, w[j+1])
			if d == "" {
				return call, false
			}
			call.dir = d
			j += 2
		case a == "-c" && j+1 < len(w):
			if key, val, found := strings.Cut(w[j+1], "="); found && strings.EqualFold(key, "core.hooksPath") {
				if val == "" || val == "/dev/null" {
					return call, false
				}
				call.hooks = val
			}
			j += 2
		case a == "--git-dir" || a == "--work-tree" || strings.HasPrefix(a, "--git-dir=") || strings.HasPrefix(a, "--work-tree="):
			return call, false // somewhere else: Takt doesn't follow it
		case a == "--namespace" || a == "--exec-path" || a == "--config-env":
			j += 2
		default:
			j++
		}
	}
	if j >= len(w) || call.dir == "" || !filepath.IsAbs(call.dir) {
		return call, false
	}
	for _, e := range append(append([]string(nil), env...), k.envList()...) {
		switch e {
		case "LEFTHOOK=0", "LEFTHOOK=false", "HUSKY=0", "OVERCOMMIT_DISABLE=1":
			return call, false
		}
	}
	sub, args := w[j], w[j+1:]
	opts := args
	if n := slices.Index(args, "--"); n >= 0 {
		opts = args[:n]
	}
	has := func(names ...string) bool {
		for _, a := range opts {
			if slices.Contains(names, a) {
				return true
			}
		}
		return false
	}
	if has("--no-verify") {
		return call, false
	}
	noVerify := func(at int) string { // the line with --no-verify after word at
		return strings.TrimSpace(c.src[c.words[call.first].start:c.words[at].end] + " --no-verify" + c.src[c.words[at].end:c.words[len(c.words)-1].end])
	}
	switch sub {
	case "commit":
		if has("--dry-run") || shortFlag(opts, 'n', "mFcCtSu") {
			return call, false
		}
		call.hook, call.retry = "pre-commit", noVerify(j)
	case "merge":
		switch {
		case has("--abort", "--quit", "--no-commit", "--squash", "--ff-only"):
			return call, false
		case has("--continue"):
			call.hook = "pre-commit"
		default:
			call.hook = "pre-merge-commit"
		}
		call.retry = noVerify(j)
	case "rebase":
		if !has("--continue") {
			return call, false
		}
		// rebase has no --no-verify for the commits it makes.
		call.hook = "pre-commit"
		call.retry = strings.TrimSpace(c.src[c.words[call.first].start:c.words[gitWord].end] + " -c core.hooksPath=/dev/null" + c.src[c.words[gitWord].end:c.words[len(c.words)-1].end])
	case "am":
		if has("--abort", "--skip", "--quit", "--show-current-patch") {
			return call, false
		}
		call.hook, call.retry = "pre-applypatch", noVerify(j)
	case "push":
		if has("--dry-run") || shortFlag(opts, 'n', "") {
			return call, false
		}
		call.hook, call.retry = "pre-push", noVerify(j)
	default:
		return call, false
	}
	call.verb = sub
	return call, true
}

// sameDir says whether a and b are one folder (git gives the top folder
// with its links resolved).
func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// shortFlag says whether a cluster of short options (-an, -nm "x") holds
// flag, reading each up to the first of takesValue (whose value follows).
func shortFlag(args []string, flag byte, takesValue string) bool {
	for _, a := range args {
		if len(a) < 2 || a[0] != '-' || a[1] == '-' {
			continue
		}
		for i := 1; i < len(a); i++ {
			if a[i] == flag {
				return true
			}
			if strings.IndexByte(takesValue, a[i]) >= 0 {
				break
			}
		}
	}
	return false
}

// envList are the variables the line set before the command, as NAME=value.
func (k *checker) envList() []string {
	var out []string
	for n, v := range k.vars {
		out = append(out, n+"="+v)
	}
	return out
}

// resolveFrom is p from dir, "" when it can't tell.
func (k *checker) resolveFrom(dir, p string) string {
	p, ok := k.expand(p)
	if !ok || p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, p)
}

type repoHooks struct {
	top, hooks string
	ok         bool
}

// repoHooksCache keeps what git said for a folder: the hook process checks
// a line twice (before and after it knows the project's local: list).
var repoHooksCache = map[string]repoHooks{}

// repositoryHooks asks git for the repository at dir: its top folder and
// the folder its hooks are in (core.hooksPath, else the common .git/hooks
// a worktree shares with its repository).
func repositoryHooks(dir string) (top, hooks string, ok bool) {
	if r, found := repoHooksCache[dir]; found {
		return r.top, r.hooks, r.ok
	}
	defer func() { repoHooksCache[dir] = repoHooks{top, hooks, ok} }()
	ctx, cancel := context.WithTimeout(context.Background(), gitHookTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-path", "hooks")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return "", "", false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return "", "", false
	}
	top, hooks = filepath.Clean(lines[0]), filepath.Clean(lines[1])
	if !filepath.IsAbs(hooks) {
		hooks = filepath.Join(top, hooks)
	}
	return top, hooks, true
}

// hookRun is one command line a hook runs, and the folder it runs in.
// kind is where it came from: "file" (the hook script, at path),
// "husky" (Husky's script the hook runs, at path) or "manager" (one
// command of a hook manager's configuration).
type hookRun struct {
	src, dir   string
	kind, path string
}

// hookCommands lists what the hook named hook runs in the repository at
// top: the hook file's own lines, then those of the hook manager it hands
// over to. Nothing when the hook isn't there or can't run.
func hookCommands(top, hooksDir, hook string, env []string) []hookRun {
	body, ok := readHookFile(filepath.Join(hooksDir, hook), true)
	if !ok {
		return nil
	}
	runs := []hookRun{{src: body, dir: top, kind: "file", path: filepath.Join(hooksDir, hook)}}
	// Husky 9: core.hooksPath is .husky/_, whose hooks run .husky/<hook>.
	if filepath.Base(hooksDir) == "_" && filepath.Base(filepath.Dir(hooksDir)) == ".husky" {
		p := filepath.Join(filepath.Dir(hooksDir), hook)
		if b, ok := readHookFile(p, false); ok {
			runs = append(runs, hookRun{src: b, dir: top, kind: "husky", path: p})
		}
	}
	var managed []hookRun
	switch {
	case strings.Contains(body, "lefthook"):
		managed = lefthookRuns(top, hook)
	case strings.Contains(body, "overcommit"):
		managed = overcommitRuns(top, hook)
	case strings.Contains(body, "pre_commit") || strings.Contains(body, "pre-commit hook-impl"):
		managed = preCommitRuns(top, hook, env)
	}
	for i := range managed {
		managed[i].kind = "manager"
	}
	return append(runs, managed...)
}

// readHookFile reads a small regular file; executable says git runs it
// only when it is executable (it skips the others with a warning).
func readHookFile(p string, executable bool) (string, bool) {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxScriptBytes {
		return "", false
	}
	if executable && runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0 {
		return "", false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	return string(b), true
}

// readYAML reads the first of names in dir that is there, small, and YAML.
func readYAML(dir string, names ...string) (map[string]any, bool) {
	for _, n := range names {
		b, ok := readHookFile(filepath.Join(dir, n), false)
		if !ok {
			continue
		}
		var m map[string]any
		if yaml.Unmarshal([]byte(b), &m) != nil {
			return nil, false
		}
		return m, true
	}
	return nil, false
}

// lefthookTemplate matches Lefthook's {staged_files}, {push_files}, {0}...
var lefthookTemplate = strings.NewReplacer("{staged_files}", "", "{push_files}", "", "{all_files}", "", "{files}", "", "{0}", "", "{1}", "", "{2}", "")

// lefthookRuns are the run: lines of hook in Lefthook's configuration
// (commands:, jobs:, and scripts: under .lefthook/<hook>/).
func lefthookRuns(top, hook string) []hookRun {
	var runs []hookRun
	for _, names := range [][]string{
		{"lefthook.yml", ".lefthook.yml", "lefthook.yaml", ".lefthook.yaml", ".config/lefthook.yml", ".config/lefthook.yaml"},
		{"lefthook-local.yml", ".lefthook-local.yml", "lefthook-local.yaml", ".lefthook-local.yaml"},
	} {
		cfg, ok := readYAML(top, names...)
		if !ok {
			continue
		}
		section, _ := cfg[hook].(map[string]any)
		if section == nil {
			continue
		}
		add := func(entry map[string]any) {
			dir := top
			if root, _ := entry["root"].(string); root != "" {
				dir = filepath.Join(top, root)
			}
			if run, _ := entry["run"].(string); strings.TrimSpace(run) != "" {
				runs = append(runs, hookRun{src: strings.TrimSpace(lefthookTemplate.Replace(run)), dir: dir})
			}
			if script, _ := entry["script"].(string); script != "" {
				runner, _ := entry["runner"].(string)
				p := filepath.ToSlash(filepath.Join(".lefthook", hook, script))
				if runner == "" {
					runner = "sh"
				}
				runs = append(runs, hookRun{src: runner + " " + p, dir: top})
			}
		}
		if cmds, ok := section["commands"].(map[string]any); ok {
			names := make([]string, 0, len(cmds))
			for n := range cmds {
				names = append(names, n)
			}
			slices.Sort(names)
			for _, n := range names {
				if entry, ok := cmds[n].(map[string]any); ok {
					add(entry)
				}
			}
		}
		if scripts, ok := section["scripts"].(map[string]any); ok {
			names := make([]string, 0, len(scripts))
			for n := range scripts {
				names = append(names, n)
			}
			slices.Sort(names)
			for _, n := range names {
				entry, _ := scripts[n].(map[string]any)
				if entry == nil {
					entry = map[string]any{}
				}
				entry["script"] = n
				add(entry)
			}
		}
		var jobs func(list []any)
		jobs = func(list []any) {
			for _, j := range list {
				entry, ok := j.(map[string]any)
				if !ok {
					continue
				}
				add(entry)
				if g, ok := entry["group"].(map[string]any); ok {
					if inner, ok := g["jobs"].([]any); ok {
						jobs(inner)
					}
				}
			}
		}
		if list, ok := section["jobs"].([]any); ok {
			jobs(list)
		}
	}
	return runs
}

// overcommitBuiltins are Overcommit's own hooks that run a test suite,
// and the command they run.
var overcommitBuiltins = map[string]string{
	"RSpec": "rspec", "Minitest": "rake test", "Pytest": "pytest", "GoTest": "go test ./...",
	"CargoTest": "cargo test", "PhpUnit": "phpunit", "TestUnit": "rake test",
}

// overcommitRuns are the commands hook's section of .overcommit.yml runs:
// each enabled hook's command:, or a test runner it has built in.
func overcommitRuns(top, hook string) []hookRun {
	section := map[string]string{"pre-commit": "PreCommit", "pre-push": "PrePush"}[hook]
	if section == "" {
		return nil
	}
	cfg, ok := readYAML(top, ".overcommit.yml")
	if !ok {
		return nil
	}
	hooks, _ := cfg[section].(map[string]any)
	names := make([]string, 0, len(hooks))
	for n := range hooks {
		names = append(names, n)
	}
	slices.Sort(names)
	var runs []hookRun
	for _, n := range names {
		entry, ok := hooks[n].(map[string]any)
		if !ok || n == "ALL" || entry["enabled"] == false {
			continue
		}
		cmd := ""
		switch c := entry["command"].(type) {
		case string:
			cmd = c
		case []any:
			var parts []string
			for _, p := range c {
				if s, ok := p.(string); ok {
					parts = append(parts, s)
				}
			}
			cmd = strings.Join(parts, " ")
		}
		if cmd == "" && entry["enabled"] == true {
			cmd = overcommitBuiltins[n]
			if n == "RakeTarget" {
				if t, ok := entry["targets"].([]any); ok {
					for _, x := range t {
						if s, ok := x.(string); ok {
							cmd = "rake " + s
							break
						}
					}
				}
			}
		}
		if cmd != "" {
			runs = append(runs, hookRun{src: cmd, dir: top})
		}
	}
	return runs
}

// preCommitRuns are the entries of the local hooks in
// .pre-commit-config.yaml that run at hook's stage and aren't in SKIP.
// Hooks from other repositories are defined there, not here: they are
// mostly linters, and Takt doesn't fetch them.
func preCommitRuns(top, hook string, env []string) []hookRun {
	cfg, ok := readYAML(top, ".pre-commit-config.yaml", ".pre-commit-config.yml")
	if !ok {
		return nil
	}
	stage := strings.TrimPrefix(hook, "pre-")
	atStage := func(stages []any) bool {
		for _, s := range stages {
			if s == hook || s == stage {
				return true
			}
		}
		return false
	}
	defaults, _ := cfg["default_stages"].([]any)
	var skip []string
	for _, e := range env {
		if v, found := strings.CutPrefix(e, "SKIP="); found {
			skip = strings.Split(v, ",")
		}
	}
	repos, _ := cfg["repos"].([]any)
	var runs []hookRun
	for _, r := range repos {
		repo, _ := r.(map[string]any)
		if repo == nil || repo["repo"] != "local" {
			continue
		}
		hooks, _ := repo["hooks"].([]any)
		for _, h := range hooks {
			entry, _ := h.(map[string]any)
			if entry == nil {
				continue
			}
			id, _ := entry["id"].(string)
			if slices.Contains(skip, id) {
				continue
			}
			stages, _ := entry["stages"].([]any)
			if stages == nil {
				stages = defaults
			}
			if stages != nil && !atStage(stages) {
				continue
			}
			cmd, _ := entry["entry"].(string)
			if args, ok := entry["args"].([]any); ok {
				for _, a := range args {
					if s, ok := a.(string); ok {
						cmd += " " + s
					}
				}
			}
			if strings.TrimSpace(cmd) != "" {
				runs = append(runs, hookRun{src: cmd, dir: top})
			}
		}
	}
	return runs
}
