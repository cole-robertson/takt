---
layout: default
title: Run jobs from agents
nav_order: 1
description: Give Claude Code, Codex and other coding agents Takt's skill and MCP server, and the job features they use.
---

# Run jobs from agents

**Give every project an image.** A project's jobs run on any of your machines only when it has one: a `.devcontainer/`, a root `Dockerfile`, or `image:` in `takt.yml`. Without it, Takt runs them only on the machine that submitted them, and your other machines sit idle. The skill tells agents to check first and, when a project has none, to create `.devcontainer/devcontainer.json` and `.devcontainer/Dockerfile` with its build and test tools; `takt run`, the hook and the dashboard say so too.

## Connect your agents

Installing Takt teaches your coding agents to use it. Every install (the installer, `takt join`, a join line, `takt setup`) finds the agents on that machine, writes Takt's skill for each (the one built into this Takt, so it always matches), registers Takt's MCP server where it can, and adds [the hook](#the-hook) to agents that run one before a shell command:

| Agent | Skill | MCP server | Hook |
| :--- | :--- | :--- | :--- |
| Claude Code | `~/.claude/skills/takt` | `claude mcp add --scope user takt -- <takt> mcp` | `~/.claude/settings.json` |
| Codex | `~/.codex/skills/takt` | `codex mcp add takt -- <takt> mcp` | `~/.codex/hooks.json` |
| Cursor | `~/.cursor/skills/takt` | an entry in `~/.cursor/mcp.json` | |
| Antigravity | `~/.gemini/config/skills/takt` | | |
| Others reading `~/.agents` | `~/.agents/skills/takt` | | |

The skill tells them never to run heavy work in the session, to ask for what a job needs rather than a machine, to wait for the result instead of polling, and to read the result line to size the next run. The installer's summary says which agents got what. An update rewrites the skill; `takt uninstall` takes back exactly what it added; `--no-agents` skips all of it. For an agent installed later, or to add the hook to an earlier install: `takt skill install --agents claude,codex,cursor,antigravity`. Agents on any joined machine submit to the whole fleet; see [How Takt works](/how-it-works/#agents-on-more-than-one-machine).

The repository also has a Claude Code plugin with all three, in `plugins/claude-code`. Every tool tells the agent: *Takt queues work across your machines; it never vetoes a task.* So agents hand Takt their heavy work instead of running it in their session, or skipping it.

On Linux, start agent sessions protected, so a runaway job is stopped before the session is:

```sh
takt agent -- claude      # or, inside a running session: takt protect --self
```

## The hook

The skill tells agents what to send to Takt; the hook makes sure. It is a `PreToolUse` hook on the shell tool, `takt hook pre-tool`, and it runs for every session, subagents and headless `claude -p` runs included. When a command would start heavy work in the agent's own session, the hook moves that command into a Takt job: it rewrites the command line so the heavy command runs through `takt run`, in place, and leaves the rest of the line as it was:

```text
bundle exec rspec spec/upload_spec.rb | tail -20 > out.txt
```

runs as

```text
takt run --name "webapp: upload_spec" --from-hook command -- bundle exec rspec spec/upload_spec.rb | tail -20 > out.txt
```

The pipes and redirections still act on this machine, and the line exits with the job's exit code. Before anything runs, the line prints on stderr that the command was moved into a Takt job, that the job runs the working tree with its uncommitted changes, and that it may take a few minutes on its first run (the same note goes into the agent's context where the harness takes one), so an agent whose output goes through `| tail` doesn't take the silence for a stuck command. The job's first line then says which job it is: `takt: ran this as Takt job <id> (the Takt hook moved it out of your session; takt logs <id> has the full log)`. A `cd` earlier on the line, variables set before the command (passed on with `--env NAME`, so their values never show) and Xcode's need for a Mac (`--feature darwin`) carry over. A test run that writes back into the checkout (snapshot or golden-file updates: `jest -u`, `--update-snapshots`, `-update`, `cargo insta`, a variable such as `UPDATE_SNAPSHOTS=1`) runs `--here`, in the checkout itself. Agents can still run `takt run` themselves for more control: a name, a size, `--detach`, artifacts.

In Claude Code the rewritten line goes through the session's usual permission rules and prompts, as the typed one would have. Codex takes a rewritten command only together with an allow, so there the hook allows the rewritten line.

Where a line can't be rewritten in place, the hook denies it instead and gives the exact command to run: heavy work inside `bash -c '...'` or a heredoc, over `ssh`, and sleep loops that wait on a Takt job. With `TAKT_HOOK=deny` in the environment (for every project) or `hook: deny` in a project's [`takt.yml`](/takt-yml/), the hook denies all heavy commands, as it did before:

```text
Takt: this starts a test runner in your session. [...] Run it as:

  takt run --name "chatwithwork: upload_test" -- bin/rails test test/system/upload_test.rb
```

| Moved into a Takt job (or denied over `ssh <host> '...'`) | Runs as usual |
| :--- | :--- |
| Test runners, even for one file: `bin/rails test`, `rspec`, `cargo test`, `go test`, `pytest`, `npm test`, `vitest`, `playwright test`, `xcodebuild` | `git`, `gh`, `grep`, `cat`, `sed`, `ls` and other reading and searching |
| Builds: `cargo build`/`check`/`clippy`/`run`, `make` (no target, or `test`, `build`, `check`, `all`, `ci`...), Gradle, Maven, Bazel, `swift build`, `npm run build` | `go build`, `go vet`, `go run`, `gofmt`, `cargo fmt` |
| Containers: `docker`/`podman` `build`, `run`, `compose up` | `docker ps`, `docker exec`, `docker logs` |
| Browsers (`chromium`, `playwright`, `cypress`), servers (`bin/dev`, `rails server`, `npm run dev`), databases, emulators | Linters and formatters on files: `rubocop`, `eslint`, `ruff` |
| Renders (`hyperframes render`, `blender -b`) and evals (`promptfoo eval`) | `npm ci`, `ffprobe`, `--help` and `--version` of anything, and listings that run nothing (`rake -T`, `bin/rails -T`, `playwright test --list`) |
| | Anything already through Takt: `takt run ...`, `takt wait` |

It looks through `&&`, pipes, `bash -c '...'`, heredocs, `bundle exec`, `npx`, `uv run`, `timeout`, `nohup`, `setsid` and the like. It reads the scripts a command runs (`bash shots.sh`, `./watch.sh`, and ones written from a heredoc earlier in the same command) when they are local and under 64 KB: a shell script by the same rules, a `node` or `python3` script as a browser when it launches one through Playwright, Puppeteer or Selenium. A script that sends its work to Takt itself (`takt run` inside) runs. A sleep loop that waits on a Takt job (`takt logs <id>`, `takt status` with a job id, or a grep for its `takt:` result line) is denied, with `takt wait <id>` to run instead; one that greps `takt logs <id>` for a line, such as a dev server's ready line, gets `takt logs <id> --until '<regex>'` with its pattern filled in. A command inside a Takt job (`TAKT_JOB_ID` set) is the job's own work and runs. The hook fails open: if it can't read the event, it lets the command run.

A git command that runs a repository hook (`git commit`, `git merge`, `git rebase --continue`, `git am`, `git push`) is checked for what the hook runs: the hook file in `core.hooksPath` or the repository's `.git/hooks` (a worktree's included), and the commands of the hook manager it hands over to (Lefthook, Overcommit, Husky, and the local hooks of the pre-commit framework). When the hook would start a test suite or a build in the session, the hook rewrites the git command into the hook's checks as a Takt job, then the git command as typed with the hook skipped (`--no-verify`, or `-c core.hooksPath=/dev/null` for `git rebase --continue`, which has none):

```text
{ takt run --name "chatwithwork: pre-commit checks" --from-hook pre-commit/commit -- bundle exec rubocop && bin/rails test && git commit --no-verify -m "Fix upload limit"; }
```

The checks are the hook manager's commands joined with `&&`, a hook script the repository holds (`sh .husky/pre-commit`), or a short shell script from `.git/hooks` inline (`sh -c '...'`). Only the checks become a job, so they run wherever the fleet has room, and the commit happens only when they pass. When the hook changes files (a formatter or linter that fixes them, `lint-staged`, a `git add`), the checks run `--here`, in the checkout, since a job on a snapshot can't write back. When Takt can't make the checks one command (a long script in `.git/hooks`, one that reads where it is), it denies the git command and gives the two lines to run instead. A git command with `--no-verify` (or `-n` for `git commit`), or a hook that isn't there, isn't executable, or does only quick checks, runs as usual.

On Linux, the hook also tells an agent when its own session is stalled at its memory cap: when the session's scope in `takt-agents.slice` is within 5% of its `MemoryHigh` (else `MemoryMax`) and its processes all waited for memory at least 20% of the last 10 seconds (memory PSI `full avg10`). The command still runs; the agent reads, beside it (and first in the MCP `status` answer):

```text
Takt: this session is at its memory cap (12.5G of 12G, 98% stalled), so everything in it, you included, runs slowly while the machine has memory to spare. The biggest processes here are: pid 41022 ruby bin/minitest-queue (3.1G); [...]. Move that work to `takt run` and stop them by their exact pid.
```

The list leaves out the agent and the hook's own shell. Below the cap, or outside a Takt scope, the hook says nothing.

When a project keeps some commands in the session on purpose, say fast unit tests, it lists them in `takt.yml` under [`local`](/takt-yml/#commands-that-stay-local); the hook leaves exactly those alone. `takt uninstall` takes the hook out again and leaves the agents' other hooks alone.

### Trusting the hook in Codex

Codex (0.129 and later) runs a hook from `~/.codex/hooks.json` only once you have trusted it, and skips it until then, `codex exec` runs included. Takt doesn't record that trust for you: Codex keeps it as a hash of its own form of the hook, which it doesn't document. So when Takt adds its hook to Codex, or changes it (because `takt` moved), the installer says so in one line. Start `codex` and choose **Trust all and continue** when it says hooks need review, or open `/hooks` and trust `takt hook pre-tool`. A one-off `codex exec --dangerously-bypass-hook-trust` runs hooks without trust, for that run only.

`takt hook check` says, for each agent here that runs hooks, whether Takt's hook is in place and runs, and exits 1 when one won't: for Codex, whether its `config.toml` records trust for Takt's entry, or has it turned off. If Codex says the hook changed, trust it again in `/hooks`.

## What an agent gets

- **A blocking run.** `takt run` waits for the job and exits with its code; the MCP `run` tool answers inline when the job ends within 10 seconds, and `wait` waits up to 9 minutes a call (it says to call again while the job runs). For a line partway through a running job, such as a dev server's ready line, `takt logs <id> --until '<regex>'` (MCP `logs` with `until`) returns as soon as one matches. Agents never poll. If the agent goes away, its job is cancelled; `--detach` jobs keep running.
- **Scripts that use Takt themselves.** A `takt run` inside a Takt job (a project's `bin/ci` that sends its steps to Takt, run with `takt run -- bin/ci`) runs in that job, under its limits, and says so, rather than queueing another job, unless it asks for something that job may lack (a `--feature`, `--with`, `--artifact`, `--here` or `--machine`).
- **Its own changes.** Each job ships the agent's working tree as a git snapshot, uncommitted changes included, so it tests exactly what the agent just wrote. `--with ../lib` ships another local repository the same way, beside it, for an app built against a library that isn't pushed yet. Takt never touches your branches.
- **Shared identical runs.** Two agents asking for the same command on the same snapshot, with the same features, environment and setup, share one run: the second attaches to the first while it's queued or running. Each gets the run's artifacts in its own checkout. `takt status` counts these as dedupe hits. `--no-cache` runs afresh.
- **Groups that fail fast.** Jobs with the same `--group` are cancelled on every machine as soon as one fails:

  ```sh
  UNIT=$(takt run --detach --group check-1 -- go test ./... | awk '{print $1}')
  LINT=$(takt run --detach --group check-1 -- golangci-lint run | awk '{print $1}')
  takt wait "$UNIT" & takt wait "$LINT" & wait
  ```

- **Supersede.** A newer job with the same `--supersede` key cancels the older one, queued or running.
- **Sizing feedback.** The result line says what the job used against what it asked, and a hint when it asked for far too much. Leave the size out and Takt sizes it from history: the job's own runs, or, for a name it hasn't seen, its project's runs of the same command and features. The result line says which. A `--here` job that starts containers (`docker build`, `docker run`, `podman`) runs its work in the engine's processes: its result says so, and the run sizes nothing. On Linux its Docker containers still run under its memory cap, count toward what it used, and are removed when it ends (see [containers a `--here` job starts](/safety/#containers-a---here-job-starts)).
- **Artifacts.** `--artifact <path, glob or folder>` copies files back to the working directory when the job ends, passed or failed. A failed job also brings back the screenshots its log names under `tmp/screenshots/` or `tmp/capybara/` (failed Rails and Capybara system tests), up to 10.
- **Failure hints.** When a failed job's log shows what it lacked, the result says how to run it again: `no such module 'XCTest'`, or `xcodebuild` missing (`command not found`, `requires Xcode`), under `--feature darwin` gets `--feature xcode`, since a darwin VM has only the command line tools.

See the [CLI](/cli/) and [MCP](/mcp/) references for every flag and tool.
