package hook

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The incident: an agent's `git commit -q --no-edit` ran the repository's
// pre-commit hook, which ran the whole test suite (test-queue, 16 workers)
// in the session. The hook saw only `git commit`.

// gitRepo makes a repository named name with the files given (a name
// ending in * is made executable, without the *).
func gitRepo(t *testing.T, name string, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	// Only the repository's own configuration: no hooks path from the
	// person's global one.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	writeFiles(t, dir, files)
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, "*") {
			name, mode = strings.TrimSuffix(name, "*"), 0o755
		}
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
}

func hookReason(t *testing.T, cmd, cwd string) string {
	t.Helper()
	out := runHook(t, event(cmd, cwd), nil)
	if out == "" {
		return ""
	}
	var res output
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	return res.HookSpecificOutput.PermissionDecisionReason
}

func TestGitCommitRunsThePreCommitHooksSuite(t *testing.T) {
	repo := gitRepo(t, "rubyllm", map[string]string{
		".git/hooks/pre-commit*": "#!/bin/sh\nset -e\nbundle exec rubocop\nbundle exec minitest-queue test/**/*_test.rb\n",
		".git/hooks/pre-push*":   "#!/bin/sh\necho pushing\n",
	})
	r := hookReason(t, "git add -A && git commit -q --no-edit", repo)
	for _, want := range []string{
		"runs the repository's pre-commit hook, which starts a test runner",
		`takt run --name "rubyllm: pre-commit checks" -- bundle exec minitest-queue test/**/*_test.rb`,
		"git commit --no-verify -q --no-edit",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("missing %q in:\n%s", want, r)
		}
	}
	// Skipping the hook, or a light hook, runs.
	for _, cmd := range []string{
		"git commit --no-verify -m x",
		"git commit -nm x",
		"git commit -an -m x",
		"HUSKY=0 LEFTHOOK=0 git commit -m x",
		"git -c core.hooksPath=/dev/null commit -m x",
		"git push origin main",
		"git status",
		"git log --oneline -3",
		"git rebase main",
	} {
		if r := hookReason(t, cmd, repo); r != "" {
			t.Errorf("%q: denied: %s", cmd, r)
		}
	}
	if hookReason(t, "git commit -m n", repo) == "" {
		t.Error("-m n is a message: the hook runs")
	}
	// From a folder inside it, the job runs at the top, where the hook does.
	sub := filepath.Join(repo, "lib")
	_ = os.MkdirAll(sub, 0o755)
	if r := hookReason(t, "git commit -m x", sub); !strings.Contains(r, "--cwd "+repo+" -- bundle exec minitest-queue") {
		t.Errorf("from a subfolder:\n%s", r)
	}
	// rebase --continue has no --no-verify.
	if r := hookReason(t, "git rebase --continue", repo); !strings.Contains(r, "git -c core.hooksPath=/dev/null rebase --continue") {
		t.Errorf("rebase:\n%s", r)
	}
	// takt.yml local: keeps the hook's command, or the git command, here.
	writeFiles(t, repo, map[string]string{"takt.yml": "local:\n  - bundle exec minitest-queue\n"})
	if r := hookReason(t, "git commit -m x", repo); r != "" {
		t.Errorf("local: hook command: %s", r)
	}
	writeFiles(t, repo, map[string]string{"takt.yml": "local: git commit\n"})
	if r := hookReason(t, "git commit -m x", repo); r != "" {
		t.Errorf("local: git commit: %s", r)
	}
}

func TestGitHookThatIsNotExecutableOrMissingRuns(t *testing.T) {
	repo := gitRepo(t, "p", map[string]string{".git/hooks/pre-commit": "#!/bin/sh\ncargo test\n"})
	if r := hookReason(t, "git commit -m x", repo); r != "" {
		t.Errorf("git doesn't run a hook that isn't executable: %s", r)
	}
	plain := filepath.Join(t.TempDir(), "notarepo")
	_ = os.MkdirAll(plain, 0o755)
	if r := hookReason(t, "git commit -m x", plain); r != "" {
		t.Errorf("outside a repository: %s", r)
	}
}

func TestGitPushRunsPrePushScript(t *testing.T) {
	repo := gitRepo(t, "app", map[string]string{
		".git/hooks/pre-push*": "#!/bin/sh\nscript/ci\n",
		"script/ci*":           "#!/bin/sh\nnpm run lint\nnpm test\n",
	})
	r := hookReason(t, "git push -u origin feature", repo)
	if !strings.Contains(r, `takt run --name "app: pre-push checks" -- script/ci`) || !strings.Contains(r, "git push --no-verify -u origin feature") {
		t.Errorf("pre-push:\n%s", r)
	}
	if r := hookReason(t, "git push --dry-run origin feature", repo); r != "" {
		t.Errorf("dry run: %s", r)
	}
}

// A worktree shares its repository's hooks, and its jobs are named after
// the repository.
func TestGitHooksInAWorktree(t *testing.T) {
	repo := gitRepo(t, "chatwithwork", map[string]string{
		".git/hooks/pre-commit*": "#!/bin/sh\nbin/rails test\n",
		"README":                 "x\n",
	})
	git(t, repo, "add", "README")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--no-verify", "-m", "init")
	wt := filepath.Join(t.TempDir(), "agent-a1")
	git(t, repo, "worktree", "add", "-q", wt)
	r := hookReason(t, "git commit -m x", wt)
	if !strings.Contains(r, `takt run --name "chatwithwork: pre-commit checks" -- bin/rails test`) {
		t.Errorf("worktree:\n%s", r)
	}
}

func TestHookManagers(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		cmd   string
		want  string // the command the takt run line runs; "" when it runs
	}{
		{
			name: "lefthook",
			files: map[string]string{
				".git/hooks/pre-commit*": "#!/bin/sh\ncall_lefthook run \"pre-commit\" \"$@\"\n",
				"lefthook.yml":           "pre-commit:\n  parallel: true\n  commands:\n    lint:\n      run: bundle exec rubocop {staged_files}\n    tests:\n      run: bin/rails test\n",
			},
			cmd: "git commit -m x", want: "bin/rails test",
		},
		{
			name: "lefthook jobs",
			files: map[string]string{
				".git/hooks/pre-push*": "#!/bin/sh\nlefthook run pre-push\n",
				".lefthook.yml":        "pre-push:\n  jobs:\n    - name: lint\n      run: eslint .\n    - group:\n        jobs:\n          - run: npx vitest run\n",
			},
			cmd: "git push", want: "npx vitest run",
		},
		{
			name: "lefthook light",
			files: map[string]string{
				".git/hooks/pre-commit*": "#!/bin/sh\nlefthook run pre-commit\n",
				"lefthook.yml":           "pre-commit:\n  commands:\n    lint:\n      run: gofmt -l .\npre-push:\n  commands:\n    t:\n      run: go test ./...\n",
			},
			cmd: "git commit -m x",
		},
		{
			name: "overcommit",
			files: map[string]string{
				".git/hooks/pre-push*": "#!/usr/bin/env ruby\n# overcommit hook\nrequire 'overcommit'\n",
				".overcommit.yml":      "PrePush:\n  RSpec:\n    enabled: true\n  Custom:\n    enabled: false\n    command: ['cargo', 'test']\n",
			},
			cmd: "git push", want: "rspec",
		},
		{
			name: "overcommit command",
			files: map[string]string{
				".git/hooks/pre-commit*": "#!/usr/bin/env ruby\n# overcommit\n",
				".overcommit.yml":        "PreCommit:\n  Tests:\n    command: ['bundle', 'exec', 'rake', 'test']\n",
			},
			cmd: "git commit -m x", want: "bundle exec rake test",
		},
		{
			name: "husky",
			files: map[string]string{
				".git/config":          "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\thooksPath = .husky/_\n",
				".husky/_/pre-commit*": "#!/usr/bin/env sh\n. \"$(dirname \"$0\")/h\"\n",
				".husky/_/h":           "#!/usr/bin/env sh\n",
				".husky/pre-commit":    "npm run lint\nnpm test\n",
			},
			cmd: "git commit -m x", want: "npm test",
		},
		{
			name: "pre-commit framework",
			files: map[string]string{
				".git/hooks/pre-commit*":  "#!/usr/bin/env bash\nINSTALL_PYTHON=/usr/bin/python3\nexec \"$INSTALL_PYTHON\" -mpre_commit hook-impl \"$@\"\n",
				".pre-commit-config.yaml": "repos:\n  - repo: https://github.com/psf/black\n    rev: 24.1.0\n    hooks: [{id: black}]\n  - repo: local\n    hooks:\n      - id: slow\n        name: slow\n        entry: pytest\n        args: [-x]\n        language: system\n        stages: [pre-push]\n      - id: tests\n        name: tests\n        entry: python -m pytest\n        language: system\n",
			},
			cmd: "git commit -m x", want: "python -m pytest",
		},
		{
			name: "pre-commit framework SKIP",
			files: map[string]string{
				".git/hooks/pre-commit*":  "#!/usr/bin/env bash\nexec python3 -mpre_commit hook-impl \"$@\"\n",
				".pre-commit-config.yaml": "repos:\n  - repo: local\n    hooks:\n      - id: tests\n        entry: pytest\n        language: system\n",
			},
			cmd: "SKIP=tests git commit -m x",
		},
		{
			name: "core.hooksPath",
			files: map[string]string{
				".git/config":          "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\thooksPath = githooks\n",
				"githooks/pre-commit*": "#!/bin/sh\ncargo clippy --all-targets\n",
			},
			cmd: "git commit -m x", want: "cargo clippy --all-targets",
		},
		{
			name: "a hook that sends its work to Takt",
			files: map[string]string{
				".git/hooks/pre-commit*": "#!/bin/sh\ntakt run --name checks -- go test ./...\n",
			},
			cmd: "git commit -m x",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := gitRepo(t, "proj", nil)
			writeFiles(t, repo, c.files)
			r := hookReason(t, c.cmd, repo)
			switch {
			case c.want == "" && r != "":
				t.Errorf("denied: %s", r)
			case c.want != "" && !strings.Contains(r, `checks" -- `+c.want+"\n"):
				t.Errorf("want %q in:\n%s", c.want, r)
			}
		})
	}
}

// git -C another repository: that repository's hooks and name.
func TestGitDashCFollowsTheRepository(t *testing.T) {
	session := gitRepo(t, "session", nil)
	other := gitRepo(t, "other", map[string]string{".git/hooks/pre-commit*": "#!/bin/sh\ngo test ./...\n"})
	if r := hookReason(t, "git -C "+other+" commit -m x", session); !strings.Contains(r, `takt run --name "other: pre-commit checks" --cwd `+other+" -- go test ./...") {
		t.Errorf("-C:\n%s", r)
	}
	if r := hookReason(t, "git commit -m x", session); r != "" {
		t.Errorf("the session's own repository has no hook: %s", r)
	}
}
