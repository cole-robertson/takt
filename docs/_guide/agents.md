---
layout: default
title: Run jobs from agents
nav_order: 2
description: Give Claude Code, Codex and other coding agents Takt's skill and MCP server, and the job features they use.
---

# Run jobs from agents

## Connect your agents

Installing Takt teaches your coding agents to use it. Every install (the installer, `takt join`, a join line, `takt setup`) finds the agents on that machine, writes Takt's skill for each (the one built into this Takt, so it always matches), and registers Takt's MCP server where it can:

| Agent | Skill | MCP server |
| :--- | :--- | :--- |
| Claude Code | `~/.claude/skills/takt` | `claude mcp add --scope user takt -- <takt> mcp` |
| Codex | `~/.codex/skills/takt` | `codex mcp add takt -- <takt> mcp` |
| Cursor | `~/.cursor/skills/takt` | an entry in `~/.cursor/mcp.json` |
| Others reading `~/.agents` | `~/.agents/skills/takt` | |

The skill tells them never to run heavy work in the session, to ask for what a job needs rather than a machine, to wait for the result instead of polling, and to read the result line to size the next run. The installer's summary says which agents got what. An update rewrites the skill; `takt uninstall` takes back exactly what it added; `--no-agents` skips all of it. For an agent installed later: `takt skill install --agents claude,codex,cursor`. Agents on any joined machine submit to the whole fleet; see [How Takt works](/how-it-works/#agents-on-more-than-one-machine).

The repository also has a Claude Code plugin with both, in `plugins/claude-code`. Every tool tells the agent: *Takt queues work across your machines; it never vetoes a task.* So agents hand Takt their heavy work instead of running it in their session, or skipping it.

On Linux, start agent sessions protected, so a runaway job is stopped before the session is:

```sh
takt agent -- claude      # or, inside a running session: takt protect --self
```

## What an agent gets

- **A blocking run.** `takt run` waits for the job and exits with its code; the MCP `run` tool answers inline when the job ends within 10 seconds, and `wait` waits up to 9 minutes a call (it says to call again while the job runs). Agents never poll. If the agent goes away, its job is cancelled; `--detach` jobs keep running.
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
- **Sizing feedback.** The result line says what the job used against what it asked, and a hint when it asked for far too much. Leave the size out and Takt sizes it from history.
- **Artifacts.** `--artifact <path or glob>` copies files back to the working directory when the job ends.

See the [CLI](/cli/) and [MCP](/mcp/) references for every flag and tool.
