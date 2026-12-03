---
layout: default
title: Use Takt with agents
nav_order: 1
description: What Claude Code, Codex and other coding agents do with Takt, how they learn it on install, and how to check it works.
---

# Use Takt with agents

Installing Takt teaches the coding agents it finds on that machine. Each gets three things: a skill that tells it when and how to use Takt, Takt's MCP server, and a hook that moves heavy commands into Takt jobs. The skill comes with Takt, so updating Takt updates it.

**Give every project an image.** Without one, its jobs run only on the machine that sent them, and your other machines sit idle. The skill tells the agent to check first and add a `.devcontainer/` when there is none. See [Project images](/images/).

| You ask | The agent |
| :--- | :--- |
| "Add rate limiting and run the tests." | Writes the code, runs `takt run --name "api: tests" -- go test ./...`, waits, and reads the result line. |
| "Run the iOS tests." | Asks for `--feature xcode`. Takt starts a fresh macOS VM on a Mac that has room, waking it if it sleeps. |
| "Check this on Windows." | Asks for `--feature windows` and gets a fresh Windows 11 VM. |
| "Start the dev server and tell me when it's up." | Runs it `--here --detach`, then `takt logs <id> --until 'Listening'`. |
| "Run lint and tests in parallel." | Puts both in one `--group`, so a lint failure stops the tests. |

## Set up

The installer does it, and so do `takt join` and a join line. The summary says which agents got what. `--no-agents` skips it.

| Agent | Skill | MCP server | Hook |
| :--- | :--- | :--- | :--- |
| Claude Code | `~/.claude/skills/takt` | `claude mcp add --scope user takt -- <takt> mcp` | `~/.claude/settings.json` |
| Codex | `~/.codex/skills/takt` | `codex mcp add takt -- <takt> mcp` | `~/.codex/hooks.json` |
| Cursor | `~/.cursor/skills/takt` | an entry in `~/.cursor/mcp.json` | |
| Antigravity | `~/.gemini/config/skills/takt` | | |
| Others reading `~/.agents` | `~/.agents/skills/takt` | | |

Start a new agent session afterwards. Sessions that were already open don't have the skill yet.

For an agent you install later: `takt skill install --agents claude,codex,cursor,antigravity`. `takt uninstall` takes back exactly what Takt added. The repository also has a Claude Code plugin with all three, in `plugins/claude-code`.

On Linux, start agent sessions protected, so a runaway job is stopped before the session is:

```sh
takt agent -- claude      # or, inside a running session: takt protect --self
```

Agents on any joined machine submit to the whole fleet. See [How Takt works](/how-it-works/#agents-on-more-than-one-machine).

### Trusting the hook in Codex

Codex runs a hook from `~/.codex/hooks.json` only once you trust it, and skips it until then. Takt can't record that trust for you.

So after Takt adds or changes its hook, start `codex` and choose **Trust all and continue** when it says hooks need review. Or open `/hooks` and trust `takt hook pre-tool`. A one-off `codex exec --dangerously-bypass-hook-trust` runs hooks without trust, for that run only.

## Check it's working

```sh
takt hook check
```

It says, for each agent here that runs hooks, whether Takt's hook is in place and runs. It exits 1 when one won't, and says why: for Codex, usually that the hook isn't trusted yet.

Then ask your agent to run the project's tests. It should run them with `takt run`, and the job shows up in `takt status` and on the dashboard.

## The hook

The skill tells agents what to send to Takt. The hook makes sure, even when an agent forgets. See [The hook](/hook/) for what it moves, how it handles git hooks, and how to turn it off.

## Projects need an image

A project's jobs run on any machine only when it has an image: a `.devcontainer/` or a `Dockerfile`. Without one, they run only on the machine that sent them. Your agent adds one when it needs it. See [Project images](/images/).

## What an agent gets

- **A blocking run.** `takt run` waits for the job and exits with its code. The MCP `run` tool answers inline when the job ends within 10 seconds, and `wait` waits up to 9 minutes a call. Agents never poll. If the agent goes away, its job is cancelled; `--detach` jobs keep running.
- **A line from a running job.** `takt logs <id> --until '<regex>'` (MCP `logs` with `until`) returns as soon as a line matches, such as a dev server's ready line.
- **Its own changes.** Each job ships the agent's working tree as a git snapshot, uncommitted changes included. Takt never touches your branches. `--with ../lib` ships another local repository beside it, for an app built against a library that isn't pushed yet.
- **Shared identical runs.** Two agents asking for the same command on the same snapshot, with the same features, environment and setup, share one run. Each gets its artifacts. `--no-cache` runs afresh.
- **Groups that fail fast.** Jobs with the same `--group` are cancelled on every machine as soon as one fails:

  ```sh
  UNIT=$(takt run --detach --group check-1 -- go test ./... | awk '{print $1}')
  LINT=$(takt run --detach --group check-1 -- golangci-lint run | awk '{print $1}')
  takt wait "$UNIT" & takt wait "$LINT" & wait
  ```

- **Supersede.** A newer job with the same `--supersede` key cancels the older one, queued or running.
- **Sizing feedback.** The result line says what the job used against what it asked, with a hint when it asked for far too much. Leave the size out and Takt sizes the job from its history.
- **Artifacts.** `--artifact <path, glob or folder>` copies files back to the working directory when the job ends, passed or failed. A failed job also brings back up to 10 screenshots its log names under `tmp/screenshots/` or `tmp/capybara/`.
- **Failure hints.** When a failed job's log shows what it lacked, the result says how to run it again. A darwin job missing `XCTest` or `xcodebuild` gets `--feature xcode`.
- **Scripts that use Takt themselves.** A `takt run` inside a Takt job (a project's `bin/ci` that sends its steps to Takt) runs in that job, under its limits, unless it asks for something that job may lack.

A `--here` job that starts containers runs its work in Docker's processes: its result says so, and the run sizes nothing. On Linux those containers still count toward its memory cap. See [containers a `--here` job starts](/safety/#containers-a---here-job-starts).

See the [CLI](/cli/) and [MCP](/mcp/) references for every flag and tool.
