// Package hook is takt hook pre-tool: a coding agent's PreToolUse hook
// (Claude Code, Codex) that stops a shell command from starting heavy work
// in the agent's own session (a test runner, even for one file, a build, a
// container, a browser, a server, a render, an eval, or any of these over
// ssh on another machine), and answers with the takt run line to use
// instead. It fails open: whatever goes wrong in the hook, the command runs.
package hook

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/config"
)

// input is the part of the hook's JSON Takt reads. Claude Code and Codex
// both send tool_name, tool_input.command and cwd.
type input struct {
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
	ToolInput     struct {
		Command json.RawMessage `json:"command"`
	} `json:"tool_input"`
	Cwd string `json:"cwd"`
}

type output struct {
	HookSpecificOutput hookOutput `json:"hookSpecificOutput"`
}

type hookOutput struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

// PreTool reads one PreToolUse event from r and, when its command starts
// heavy work, writes a deny with the reason to w. It writes nothing (the
// command runs as usual) for anything else, and when anything fails.
func PreTool(r io.Reader, w io.Writer, getenv func(string) string) {
	defer func() { _ = recover() }() // a broken hook never stops the agent
	if getenv("TAKT_JOB_ID") != "" {
		return // already inside a Takt job: this is the job's own work
	}
	b, err := io.ReadAll(io.LimitReader(r, 4<<20))
	if err != nil {
		return
	}
	var in input
	if json.Unmarshal(b, &in) != nil {
		return
	}
	if in.HookEventName != "" && in.HookEventName != "PreToolUse" {
		return
	}
	command := commandText(in.ToolInput.Command)
	if command == "" {
		return
	}
	// Heavy at all? Then whose: cd ~/Code/other && go test is the other
	// project's job, named after it, and its takt.yml local: decides what
	// stays here.
	heavy := CheckIn(command, nil, in.Cwd)
	if heavy == nil {
		return
	}
	dir := in.Cwd
	if heavy.At != "" && inRepository(heavy.At) {
		dir = heavy.At
	}
	project, local := projectAt(dir)
	f := CheckIn(command, local, in.Cwd)
	if f == nil {
		return
	}
	out := output{hookOutput{HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: Reason(f, project)}}
	_ = json.NewEncoder(w).Encode(out)
}

// commandText takes the command as a string, or as Codex's argv list.
func commandText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var argv []string
	if json.Unmarshal(raw, &argv) == nil {
		if len(argv) == 3 && shells[filepath.Base(argv[0])] && strings.HasPrefix(argv[1], "-") {
			return argv[2] // ["bash", "-lc", "script"]
		}
		return strings.Join(argv, " ")
	}
	return ""
}

// projectAt names the project at dir (its repository's folder) and reads
// its takt.yml local: patterns. A takt.yml Takt can't read allows nothing
// extra; the check itself goes on.
func projectAt(dir string) (string, []string) {
	if dir == "" {
		return "project", nil
	}
	cfg, root, err := config.FindAndLoad(dir)
	if root == "" {
		root = dir
	}
	name := filepath.Base(root)
	// A git worktree is named after its repository, not its folder.
	if b, rerr := os.ReadFile(filepath.Join(root, ".git")); rerr == nil {
		if gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			if i := strings.Index(filepath.ToSlash(gitdir), "/.git/"); i > 0 {
				name = filepath.Base(gitdir[:i])
			}
		}
	}
	if err != nil || cfg == nil {
		return name, nil
	}
	return name, cfg.Local
}

// inRepository says whether dir is in a git repository.
func inRepository(dir string) bool {
	_, root, _ := config.FindAndLoad(dir)
	return root != ""
}

// Reason is what the agent reads: why the command didn't run, and the
// exact command that runs it through Takt.
func Reason(f *Finding, project string) string {
	if f.Poll {
		return pollReason(f)
	}
	if f.GitHook != "" {
		return gitHookReason(f, project)
	}
	var b strings.Builder
	if f.Over != "" {
		b.WriteString("Takt: this starts " + f.Kind + " on " + f.Over + " over ssh, where the scheduler can't see it. ")
		b.WriteString("Run it from your checkout here instead (Takt ships your code, and picks the machine):\n\n")
	} else {
		b.WriteString("Takt: this starts " + f.Kind + " in your session. Builds, tests (one file included), browsers, servers, renders and evals go through Takt, ")
		b.WriteString("since one test file can start a browser or a database per parallel worker. Run it as:\n\n")
	}
	b.WriteString("  " + Suggest(f, project) + "\n\n")
	if len(f.Exported) > 0 {
		b.WriteString("Keep setting " + strings.Join(f.Exported, ", ") + " before takt run, as your command did: --env NAME passes the value from your shell, so it never shows in the line. ")
	}
	if f.Over != "" {
		b.WriteString("If it needs something that machine has, ask for it (--feature darwin, cuda, nvenc...); never ssh to build or test. ")
	}
	b.WriteString("If it may run longer than your shell tool's timeout, start it as a background command and wait for its notification, never a sleep loop. ")
	b.WriteString("If this project keeps such a command local on purpose, it lists it under local: in takt.yml.")
	return b.String()
}

// gitHookReason says that a git command's hook starts heavy work: run
// what the hook runs as a Takt job, then the git command without it.
func gitHookReason(f *Finding, project string) string {
	var b strings.Builder
	b.WriteString("Takt: this git command runs the repository's " + f.GitHook + " hook, which starts " + f.Kind + " in your session (" + strings.TrimSpace(f.Run) + "). ")
	b.WriteString("Run the same checks as a Takt job:\n\n")
	b.WriteString("  " + Suggest(f, project) + "\n\n")
	b.WriteString("When it passes, run the git command with the hook skipped:\n\n")
	b.WriteString("  " + f.GitRetry + "\n\n")
	b.WriteString("The hook's quick checks (linters, formatters) can run in your session first. ")
	b.WriteString("If this project keeps the hook in the session on purpose, it lists its command, or the git command, under local: in takt.yml.")
	return b.String()
}

// Suggest is the takt run line for f.
func Suggest(f *Finding, project string) string {
	parts := []string{"takt run --name " + dquote(project+": "+f.What)}
	if f.Dir != "" {
		parts = append(parts, "--cwd "+f.Dir)
	}
	for _, name := range f.Exported {
		parts = append(parts, "--env "+name)
	}
	for _, e := range f.Env {
		parts = append(parts, "--env "+shellWord(e))
	}
	// Apple's tools run only on macOS: without the feature, Takt could
	// place the job on Linux, where it fails as if the code were wrong.
	for _, w := range strings.Fields(f.Run) {
		if w == "xcodebuild" || w == "xcrun" {
			parts = append(parts, "--feature darwin")
			break
		}
	}
	parts = append(parts, "--", strings.TrimSuffix(strings.TrimSpace(f.Run), "&"))
	return strings.TrimSpace(strings.Join(parts, " "))
}

func dquote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")
	return `"` + r.Replace(s) + `"`
}

func shellWord(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`*?[]{}()<>|&;#~!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
