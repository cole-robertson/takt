---
layout: default
title: CLI and MCP Reference
nav_order: 1
description: Complete command-line and Model Context Protocol tool reference for Takt.
---

# CLI and MCP Reference

## CLI commands

### Setup and fleet management

```sh
takt init
```

Inside a git repository, says how its jobs run (its devcontainer or Dockerfile, or `--here` when it has neither) and writes a commented `takt.yml` when there is none. Outside one, `takt setup` generates `~/.ssh/takt_ed25519` if missing, installs and starts the coordinator user service (`systemd --user` on Linux, `launchd` on macOS), installs `~/.agents/skills/takt/SKILL.md`, and lists hosts from `~/.ssh/config`.

```sh
takt serve
```

Runs the coordinator daemon in the foreground, listening on `~/.local/state/takt/coord.sock` (override with `TAKT_STATE_DIR`).

```sh
takt add [--name NAME] [--bin-dir DIR] [--deny-features F1,F2] [--max-cores N] [--min-priority P] <ssh-host>
```

Detects the remote OS and architecture, deploys the matching static `takt` binary to `~/.local/bin/takt`, runs `takt worker probe`, and registers the machine with any machine-side constraints.

```sh
takt machines
```

Lists every registered machine with its online/cooldown state, effective cores, live available RAM, and probed features.

### Submitting and inspecting jobs

```sh
takt run [flags] -- <command>
takt run [flags] <job>
takt submit [flags] -- <command>
takt submit [flags] <job>
```

`takt submit` returns `<job-id> <state>` immediately. `takt run` submits, blocks until completion, streams the log, and exits with the job's exit code.

`<job>` is a job named in the project's [`takt.yml`](/takt-yml/): a single word with no `--` before it, which `takt.yml` defines. Any other word is a command, as always. Flags given win over the job's keys.

| Flag | Default | Description |
| :--- | :--- | :--- |
| `--priority` | `check` | Priority class: `ship`, `check`, `explore`, `idle` |
| `--cores` | `1` | CPU cores reserved |
| `--mem` | `512M` | RAM reserved (e.g. `512M`, `8G`, `14G`) |
| `--gpu-mem` | `0` | GPU VRAM reserved in MB |
| `--feature` | `""` | What the job needs, never a machine: `darwin` (fresh macOS VM), `xcode` or `ios-simulator`, `cuda` or `gpu`, `arm64` or `amd64`. A machine name is refused |
| `--here` | `false` | Run on this machine in the working directory as it is, in one systemd scope capped at `--mem` (Linux), only for this machine's running services (dev server, local database, a browser against the local app) or attached devices. `--local` and `--feature local` are old spellings |
| `--exclusive` | `false` | Require the machine to be completely idle |
| `--kind` | normalized cmd | Job kind key for learned speed and peak-RAM history |
| `--cwd` | current dir | Working directory on the target machine |
| `--group` | `""` | Shared group ID for related jobs |
| `--fail-fast` | `false` | Cancel all active siblings in `--group` on failure |
| `--supersede` | `""` | Cancel older queued or running jobs with the same key |
| `--no-cache` | `false` | Skip in-flight deduplication: never attach to an identical running job |
| `--timeout` | `3600` | Hard timeout in seconds |

```sh
takt wait <job-id>
takt logs <job-id>
takt cancel <job-id>
takt status [--json]
```

## MCP tools

Start the stdio MCP server with `takt mcp`. Every tool description includes the instruction: *Takt queues work across your machines; it never vetoes a task. Submit work and wait for the result rather than skipping verification.*

| Tool | Purpose |
| :--- | :--- |
| `submit` | Queue a job with `command` (or `job`, a job named in the project's `takt.yml`), `work_dir`, `kind`, `cores`, `mem_mb`, `gpu_mem_mb`, `features`, `here`, `exclusive`, `priority`, `group_id`, `fail_fast`, `supersede_key`, `no_cache`, `timeout_sec`. Returns the final result inline if it finishes within 10s, otherwise returns `job_id` and `state`. |
| `wait` | Block until `job_id` finishes and return exit code, machine, duration, peak RAM, and the last 60 lines of logs. |
| `status` | Fleet snapshot: machines (reserved vs real free RAM), running and queued jobs, 24h p50/p90 submit-to-result latency, cache/dedupe hits, and wasted machine-hours by cause. |
| `logs` | Return the last `lines` (default 100) of a job's log. |
| `cancel` | Cancel a single `job_id` or every job in a `group_id`. |
| `machines` | List registered machines, probed features, constraints, and live capacity. |

## On-disk layout

- `~/.local/bin/takt` (single static binary on coordinator and workers)
- `~/.ssh/takt_ed25519` and `~/.ssh/takt_ed25519.pub` (dedicated SSH key)
- `~/.local/state/takt/takt.db` (SQLite WAL database)
- `~/.local/state/takt/coord.sock` (local Unix socket for CLI and MCP)
- `~/.local/state/takt/logs/<job-id>.log` (job output logs)
