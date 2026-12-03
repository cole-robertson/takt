package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/container"
)

// A command moved into a job of a project with no image tells the agent its
// jobs run only on this machine, and to create a .devcontainer.
func TestRewriteInAProjectWithNoImageSaysToCreateOne(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "webapp")
	_ = os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	context := func() string {
		h := rewriteHook(t, event("go test ./...", dir), nil)
		s, _ := h["additionalContext"].(string)
		return s
	}
	if got := context(); !strings.Contains(got, "webapp has no image") || !strings.Contains(got, container.AddImage) {
		t.Errorf("no image: %q", got)
	}
	_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0o644)
	if got := context(); got == "" || strings.Contains(got, "no image") {
		t.Errorf("with an image: %q", got)
	}
}

// The hook moves heavy work into a Takt job in place, rather than refuse
// it: only the heavy command becomes takt run, and the rest of the line
// (pipes, redirections, cd, loops) stays as typed, here.
func TestRewriteInPlace(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		cmd, want string
	}{
		{`bundle exec rspec spec/x_spec.rb | tail -20 > out.txt`,
			`takt run --name "p: x_spec" --from-hook command -- bundle exec rspec spec/x_spec.rb | tail -20 > out.txt`},
		{`export TOKEN=abc; cd ` + dir + ` && PARALLEL_WORKERS=1 bin/rails test test/models/user_test.rb 2>&1 | tail -5`,
			`export TOKEN=abc; cd ` + dir + ` && PARALLEL_WORKERS=1 takt run --name "p: user_test" --env TOKEN --env PARALLEL_WORKERS --from-hook command -- bin/rails test test/models/user_test.rb 2>&1 | tail -5`},
		{`for f in a b; do bundle exec rspec spec/models; done`,
			`for f in a b; do takt run --name "p: models" --from-hook command -- bundle exec rspec spec/models; done`},
		{`git status && cargo test --lib || echo failed`,
			`git status && takt run --name "p: cargo test" --from-hook command -- cargo test --lib || echo failed`},
		{`nohup bin/rails server -p 3001 > log/server.log 2>&1 &`,
			`nohup takt run --name "p: rails server" --from-hook command -- bin/rails server -p 3001 > log/server.log 2>&1 &`},
		{`xcodebuild -scheme App test`,
			`takt run --name "p: xcodebuild App" --feature darwin --from-hook command -- xcodebuild -scheme App test`},
		{`TOKEN=$(cat .token) npm test`,
			`TOKEN=$(cat .token) takt run --name "p: npm test" --env TOKEN --from-hook command -- npm test`},
		// Updating snapshots writes into the checkout: --here.
		{`npx jest -u`, `takt run --name "p: jest" --here --from-hook command -- npx jest -u`},
		{`UPDATE_SNAPSHOTS=1 go test ./...`, `UPDATE_SNAPSHOTS=1 takt run --name "p: go test" --here --env UPDATE_SNAPSHOTS --from-hook command -- go test ./...`},
	}
	for _, c := range cases {
		f := CheckIn(c.cmd, nil, dir)
		if f == nil {
			t.Errorf("%q: not heavy", c.cmd)
			continue
		}
		got, ok := Rewrite(c.cmd, f, "p")
		if !ok || got != c.want {
			t.Errorf("%q:\n got %s (%v)\nwant %s", c.cmd, got, ok, c.want)
		}
	}
	// Where it can't be rewritten in place, it is denied with the line.
	for _, cmd := range []string{
		`ssh mac 'cargo test'`,
		`bash -c 'cargo test'`,
		"bash <<'EOF'\ncargo test\nEOF",
		`until ! takt status 2>/dev/null | grep -q 20261129-030000-0702fe08; do sleep 20; done`,
	} {
		f := CheckIn(cmd, nil, dir)
		if f == nil {
			t.Errorf("%q: not heavy", cmd)
			continue
		}
		if got, ok := Rewrite(cmd, f, "p"); ok {
			t.Errorf("%q: rewritten to %s", cmd, got)
		}
	}
}

func rewriteHook(t *testing.T, in string, env map[string]string) map[string]any {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if _, set := env["TAKT_HOOK"]; !set {
		env["TAKT_HOOK"] = ""
	}
	out := runHook(t, in, env)
	if out == "" {
		return nil
	}
	var res map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	return res["hookSpecificOutput"]
}

// movedCommand is the rewritten command without the notice that opens it,
// failing the test when the notice is missing.
func movedCommand(t *testing.T, cmd any) any {
	t.Helper()
	s, _ := cmd.(string)
	if !strings.HasPrefix(s, "echo 'takt: the Takt hook moved ") {
		t.Errorf("no moved notice before the command: %q", s)
		return cmd
	}
	_, rest, ok := strings.Cut(s, " >&2; ")
	if !ok {
		t.Errorf("the moved notice doesn't go to stderr: %q", s)
		return cmd
	}
	return rest
}

func TestPreToolRewritesForClaudeCodeAndCodex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "webapp")
	_ = os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	ev := map[string]any{
		"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": dir,
		"tool_input": map[string]any{"command": "bin/rails test test/system/upload_test.rb | tail -3", "description": "Run the upload test", "timeout": 600000, "run_in_background": false},
	}
	b, _ := json.Marshal(ev)
	h := rewriteHook(t, string(b), nil)
	in, _ := h["updatedInput"].(map[string]any)
	if in == nil || movedCommand(t, in["command"]) != `takt run --name "webapp: upload_test" --from-hook command -- bin/rails test test/system/upload_test.rb | tail -3` {
		t.Fatalf("claude: %v", h)
	}
	// The whole input, the rest unchanged.
	if in["description"] != "Run the upload test" || in["timeout"] != float64(600000) || in["run_in_background"] != false {
		t.Errorf("claude input: %v", in)
	}
	// No decision: Claude Code's own permission rules judge the new line.
	if _, ok := h["permissionDecision"]; ok {
		t.Errorf("claude decision: %v", h)
	}
	// Codex (it sends turn_id) takes a rewrite only with allow.
	ev["turn_id"] = "t1"
	b, _ = json.Marshal(ev)
	h = rewriteHook(t, string(b), nil)
	if h["permissionDecision"] != "allow" || h["updatedInput"] == nil {
		t.Errorf("codex: %v", h)
	}
	// TAKT_HOOK=deny, or hook: deny in takt.yml, denies as before.
	if h := rewriteHook(t, string(b), map[string]string{"TAKT_HOOK": "deny"}); h["permissionDecision"] != "deny" {
		t.Errorf("TAKT_HOOK=deny: %v", h)
	}
	_ = os.WriteFile(filepath.Join(dir, "takt.yml"), []byte("hook: deny\n"), 0o644)
	if h := rewriteHook(t, string(b), nil); h["permissionDecision"] != "deny" {
		t.Errorf("hook: deny: %v", h)
	}
	_ = os.Remove(filepath.Join(dir, "takt.yml"))
	// Inside a Takt job, or already through Takt: nothing.
	if h := rewriteHook(t, string(b), map[string]string{"TAKT_JOB_ID": "j"}); h != nil {
		t.Errorf("in a job: %v", h)
	}
	if h := rewriteHook(t, event(`takt run --name x -- cargo test`, dir), nil); h != nil {
		t.Errorf("already takt: %v", h)
	}
	// A polling loop stays denied.
	if h := rewriteHook(t, event(`until ! takt status 2>/dev/null | grep -q 20261129-030000-0702fe08; do sleep 20; done`, dir), nil); h["permissionDecision"] != "deny" {
		t.Errorf("poll: %v", h)
	}
}

// A git command whose hook runs heavy checks: the checks as a Takt job,
// then the git command with the hook skipped, as typed.
func TestRewriteGitHooks(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		cmd   string
		want  string // "" for a deny
	}{
		{
			name:  "a short hook script, inline",
			files: map[string]string{".git/hooks/pre-commit*": "#!/bin/sh\nset -e\nbundle exec minitest-queue test\n"},
			cmd:   `git add -A && git commit -q -m "Fix it's upload"`,
			want:  `git add -A && { takt run --name "proj: pre-commit checks" --from-hook pre-commit/commit -- sh -c 'set -e` + "\n" + `bundle exec minitest-queue test' && git commit --no-verify -q -m "Fix it's upload"; }`,
		},
		{
			name:  "a hook script the repository holds",
			files: map[string]string{".git/config": "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\thooksPath = githooks\n", "githooks/pre-push*": "#!/bin/sh\ncargo test\n"},
			cmd:   `GIT_TRACE=0 git push -u origin main`,
			want:  `{ takt run --name "proj: pre-push checks" --from-hook pre-push/push -- sh githooks/pre-push && GIT_TRACE=0 git push --no-verify -u origin main; }`,
		},
		{
			name: "lefthook's commands",
			files: map[string]string{
				".git/hooks/pre-commit*": "#!/bin/sh\nlefthook run pre-commit\n",
				"lefthook.yml":           "pre-commit:\n  commands:\n    lint:\n      run: bundle exec rubocop {staged_files}\n    tests:\n      run: bin/rails test\n",
			},
			cmd:  `false || git commit -m x`,
			want: `false || { takt run --name "proj: pre-commit checks" --from-hook pre-commit/commit -- bundle exec rubocop && bin/rails test && git commit --no-verify -m x; }`,
		},
		{
			name: "a hook that fixes files runs --here",
			files: map[string]string{
				".git/hooks/pre-commit*": "#!/bin/sh\nlefthook run pre-commit\n",
				"lefthook.yml":           "pre-commit:\n  commands:\n    fix:\n      run: bundle exec rubocop -a {staged_files}\n    tests:\n      run: bin/rails test\n",
			},
			cmd:  `git commit -m x`,
			want: `{ takt run --name "proj: pre-commit checks" --here --from-hook pre-commit/commit -- bundle exec rubocop -a && bin/rails test && git commit --no-verify -m x; }`,
		},
		{
			name:  "rebase has no --no-verify",
			files: map[string]string{".git/hooks/pre-commit*": "#!/bin/sh\ngo test ./...\n"},
			cmd:   `git rebase --continue`,
			want:  `{ takt run --name "proj: pre-commit checks" --from-hook pre-commit/rebase -- sh -c 'go test ./...' && git -c core.hooksPath=/dev/null rebase --continue; }`,
		},
		{
			name:  "a hook script too long to hand over inline: denied",
			files: map[string]string{".git/hooks/pre-commit*": "#!/bin/sh\ncargo test\n" + strings.Repeat("# notes\n", maxInlineHook/8+1)},
			cmd:   `git commit -m x`,
		},
		{
			name:  "a hook that reads where it is: denied",
			files: map[string]string{".git/hooks/pre-commit*": "#!/bin/sh\ncd \"$(dirname \"$0\")/../..\"\ncargo test\n"},
			cmd:   `git commit -m x`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := gitRepo(t, "proj", nil)
			writeFiles(t, repo, c.files)
			h := rewriteHook(t, event(c.cmd, repo), nil)
			if c.want == "" {
				if h == nil || h["permissionDecision"] != "deny" {
					t.Errorf("want a deny, got %v", h)
				}
				return
			}
			in, _ := h["updatedInput"].(map[string]any)
			if in == nil || movedCommand(t, in["command"]) != c.want {
				t.Errorf("\n got %v\nwant %s", in["command"], c.want)
			}
		})
	}
}
