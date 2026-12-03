// Package hook is takt hook pre-tool: a coding agent's PreToolUse hook
// (Claude Code, Codex) that stops a shell command from starting heavy work
// in the agent's own session (a test runner, even for one file, a build, a
// container, a browser, a server, a render, an eval, or any of these over
// ssh on another machine): it rewrites the command line to run that
// command as a Takt job in place, or, where it can't (or a project or
// TAKT_HOOK=deny says so), denies it with the takt run line to use
// instead. It fails open: whatever goes wrong in the hook, the command runs.
package hook

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"takt.now/takt/internal/agentscope"
	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
)

// input is the part of the hook's JSON Takt reads. Claude Code and Codex
// both send tool_name, tool_input.command and cwd; only Codex sends
// turn_id.
type input struct {
	HookEventName string                     `json:"hook_event_name"`
	ToolName      string                     `json:"tool_name"`
	ToolInput     map[string]json.RawMessage `json:"tool_input"`
	Cwd           string                     `json:"cwd"`
	TurnID        string                     `json:"turn_id"`
}

type output struct {
	HookSpecificOutput hookOutput `json:"hookSpecificOutput"`
}

// hookOutput is Claude Code's and Codex's PreToolUse answer: a deny with
// its reason, or, with no decision, context for the model while the
// command goes on through the usual permission flow.
type hookOutput struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision,omitempty"`
	PermissionDecisionReason string `json:"permissionDecisionReason,omitempty"`
	AdditionalContext        string `json:"additionalContext,omitempty"`
	// UpdatedInput is the tool's whole input with the command rewritten.
	UpdatedInput map[string]json.RawMessage `json:"updatedInput,omitempty"`
}

// What the hook does with heavy work: rewrite it into a Takt job (the
// default), or deny it with the line to run. TAKT_HOOK=deny (for every
// project) or hook: deny in a project's takt.yml chooses denying.
const (
	modeRewrite = "rewrite"
	modeDeny    = "deny"
)

// sessionWarning is what the agent reads when its own session is stalled
// at its memory cap (Linux, in a takt-agents.slice scope); "" otherwise.
var sessionWarning = func() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	return agentscope.OwnWarning("/sys/fs/cgroup", "/proc")
}

// PreTool reads one PreToolUse event from r and, when its command starts
// heavy work, writes a deny with the reason to w. When the session it runs
// in is stalled at its memory cap, it says so: in the deny's reason, else
// as context beside a command that runs. It writes nothing (the command
// runs as usual) for anything else, and when anything fails.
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
	warning := sessionWarning()
	command := commandText(in.ToolInput["command"])
	f, project, mode, noImage := deniedCommand(command, in.Cwd)
	if getenv("TAKT_HOOK") == modeDeny {
		mode = modeDeny
	}
	var out output
	if f != nil && mode != modeDeny {
		if line, ok := Rewrite(command, f, project); ok {
			updated := make(map[string]json.RawMessage, len(in.ToolInput))
			for k, v := range in.ToolInput {
				updated[k] = v
			}
			updated["command"], _ = json.Marshal(MovedNotice(f) + line)
			context := movedContext(f)
			if noImage {
				context += "\n\n" + noImageContext(project)
			}
			if warning != "" {
				context += "\n\n" + warning
			}
			out = output{hookOutput{HookEventName: "PreToolUse", UpdatedInput: updated, AdditionalContext: context}}
			// Codex takes a rewritten command only with allow; Claude Code
			// gets none, so the rewritten line goes through its usual
			// permission rules and prompts, as the typed one would have.
			if in.TurnID != "" {
				out.HookSpecificOutput.PermissionDecision = "allow"
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
	}
	switch {
	case f != nil:
		reason := Reason(f, project)
		if warning != "" {
			reason += "\n\n" + warning
		}
		out = output{hookOutput{HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: reason}}
	case warning != "":
		out = output{hookOutput{HookEventName: "PreToolUse", AdditionalContext: warning}}
	default:
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

// deniedCommand is what in command starts heavy work in the session, the
// project it is a job of, what that project's takt.yml says the hook
// does with it, and whether the project has no image; nil when it may run.
func deniedCommand(command, cwd string) (*Finding, string, string, bool) {
	if command == "" {
		return nil, "", "", false
	}
	// Heavy at all? Then whose: cd ~/Code/other && go test is the other
	// project's job, named after it, and its takt.yml local: decides what
	// stays here.
	heavy := CheckIn(command, nil, cwd)
	if heavy == nil {
		return nil, "", "", false
	}
	dir := cwd
	if heavy.At != "" && inRepository(heavy.At) {
		dir = heavy.At
	}
	project, local, mode, noImage := projectAt(dir)
	return CheckIn(command, local, cwd), project, mode, noImage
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

// projectAt names the project at dir (its repository's folder), reads
// its takt.yml local: patterns and hook: mode, and says whether it is a
// repository with no image, whose jobs Takt runs only on this machine. A
// takt.yml Takt can't read allows nothing extra; the check itself goes on.
func projectAt(dir string) (name string, local []string, mode string, noImage bool) {
	if dir == "" {
		return "project", nil, "", false
	}
	cfg, root, err := config.FindAndLoad(dir)
	if root == "" {
		root = dir
	} else if err == nil {
		image, dockerfile := "", ""
		if cfg != nil {
			image, dockerfile = cfg.Image, cfg.Dockerfile
		}
		spec, derr := container.Detect(root, image, dockerfile)
		noImage = spec == nil && derr == nil
	}
	name = filepath.Base(root)
	// A git worktree is named after its repository, not its folder.
	if b, rerr := os.ReadFile(filepath.Join(root, ".git")); rerr == nil {
		if gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			if i := strings.Index(filepath.ToSlash(gitdir), "/.git/"); i > 0 {
				name = filepath.Base(gitdir[:i])
			}
		}
	}
	if err != nil || cfg == nil {
		return name, nil, "", noImage
	}
	return name, cfg.Local, cfg.Hook, noImage
}

// noImageContext tells the agent that project has no image, what that
// costs, and to create one.
func noImageContext(project string) string {
	return "Takt: " + project + " has no image, so Takt runs its jobs only on this machine, in this checkout as it is, and your other machines can't help. " + container.AddImage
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

// Rewrite is the agent's command line with its heavy command run as a
// Takt job in place, the rest of the line as it was: its pipes and
// redirections still act here, and its exit code is the job's. A git
// command whose hook runs heavy checks becomes those checks as a job,
// then the git command with the hook skipped. ok is false when the line
// can't be rewritten (a polling loop, a command over ssh, one inside
// bash -c, a hook whose checks Takt couldn't make one command of): then
// the hook denies it with the line to run.
func Rewrite(command string, f *Finding, project string) (string, bool) {
	if f.Poll || f.Over != "" || f.End <= f.Start || f.End > len(command) || f.RunAt < f.Start || f.RunAt > f.End {
		return "", false
	}
	if f.GitHook != "" {
		if f.Checks == "" || f.GitRetry == "" {
			return "", false
		}
		g := *f
		g.Run, g.Env = f.Checks, nil
		line := "{ " + takeLine(&g, project, true, f.GitHook+"/"+f.GitVerb) + " && " + f.GitRetry + "; }"
		return command[:f.Start] + line + command[f.End:], true
	}
	return command[:f.RunAt] + takeLine(f, project, true, "command") + command[f.End:], true
}

// MovedNotice opens a rewritten line: it tells the agent, on stderr and
// before anything else runs, that its command became a Takt job. The job's
// own first line can't do that when the command's output goes through a
// pipe (| tail holds it back until the end), and a job that first builds
// its project's image prints nothing for minutes: an agent that sees
// nothing takes it for stuck, stops it and runs it again.
func MovedNotice(f *Finding) string {
	what := "this command"
	if f.GitHook != "" {
		what = "the " + f.GitHook + " checks"
	}
	return "echo " + shellWord("takt: the Takt hook moved "+what+" into a Takt job, which runs the working tree as it is now, uncommitted changes included. Its output and exit code come back here when it ends (a first run may take a few minutes to build the project image). Wait for it, do not stop or rerun it: takt status lists it.") + " >&2; "
}

// movedContext is the same notice for the agent's context, where the
// harness supports it.
func movedContext(f *Finding) string {
	what := "your command"
	if f.GitHook != "" {
		what = "the git " + f.GitHook + " hook's checks"
	}
	return "Takt: the Takt hook moved " + what + " into a Takt job, which runs on whichever machine has room, on the working tree as it is now, uncommitted changes included. Its output and exit code come back as usual when it ends; output piped through tail or head shows nothing until then, and a first run may spend a few minutes building the project's image. It isn't stuck: wait for it, and don't stop it or run it again. `takt status` lists it, and `takt logs <id>` shows its log so far."
}

// Suggest is the takt run line for f.
func Suggest(f *Finding, project string) string {
	return takeLine(f, project, false, "")
}

// takeLine is the takt run line for f: for the agent to run (Suggest), or
// in place of its command (rewrite), where a cd and the NAME=value in
// front of it on the line have already happened, and fromHook says what
// the job's first line tells.
func takeLine(f *Finding, project string, rewrite bool, fromHook string) string {
	parts := []string{"takt run --name " + dquote(project+": "+f.What)}
	switch {
	case f.Dir == "" || (rewrite && f.DirFromCd):
	case f.DirFromCd:
		parts = append(parts, "--cwd "+f.Dir) // as typed after cd: ~ and all
	default:
		parts = append(parts, "--cwd "+shellWord(f.Dir))
	}
	if rewrite && f.Writes {
		parts = append(parts, "--here")
	}
	for _, name := range f.Exported {
		parts = append(parts, "--env "+name)
	}
	for _, e := range f.Env {
		if rewrite {
			name, _, _ := strings.Cut(e, "=")
			parts = append(parts, "--env "+name)
		} else {
			parts = append(parts, "--env "+shellWord(e))
		}
	}
	// Apple's tools run only on macOS: without the feature, Takt could
	// place the job on Linux, where it fails as if the code were wrong.
	for _, w := range strings.Fields(f.Run) {
		if w == "xcodebuild" || w == "xcrun" {
			parts = append(parts, "--feature darwin")
			break
		}
	}
	if fromHook != "" {
		parts = append(parts, "--from-hook "+fromHook)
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
