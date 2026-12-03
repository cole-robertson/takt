---
layout: default
title: MCP
nav_order: 2
description: The tools Takt's MCP server gives coding agents.
---

# MCP

`takt mcp` runs Takt's MCP server on stdio. Add it to your agent:

```sh
claude mcp add takt -- ~/.local/bin/takt mcp
codex mcp add takt -- ~/.local/bin/takt mcp
```

Every tool that runs work says: *Takt queues work across your machines; it never vetoes a task.*

| Tool | What it does |
| :--- | :--- |
| `run` | Queue a job: `command`, or `job` (a job named in `takt.yml`), with the flags above as fields. Answers inline when the job ends within 10 seconds, else returns its `job_id`; nothing notifies the agent when it ends, so it calls `wait`. |
| `wait` | Wait for a job to end: its state, exit code, machine, what it used, hints, the last lines of its log, and the artifacts written to its checkout. It waits up to `timeout_seconds` (default 540, at most 1500), sending progress notifications meanwhile, then answers that the job still runs, with where it is: call `wait` again. That keeps every call under the 1800 seconds Claude Code gives a tool call. |
| `status` | A short summary: one line per machine (state, free cores and memory, running jobs), the running and queued counts, this session's jobs with why each waits, and the first other jobs (`limit`, default 10). `machine` or `job_id` gives the full details of one. |
| `logs`, `cancel` | A job's log; cancel a job or a whole group. |
| `capabilities` | What the fleet can run now, what a setting would allow, and what only a person can change. |
| `machine_setting` | Turn a machine's Windows VMs, macOS VMs or Linux VM on or off. |
| `sleep`, `wake` | Sleep or wake a machine. |
| `protect` | Protect the calling session. |

