---
layout: default
title: Install and Quick Start
nav_order: 3
description: Install Takt in one command, add your SSH machines, and run your first scheduled jobs.
---

# Install and Quick Start

Takt ships as a single static Go binary for Linux (`amd64`, `arm64`) and macOS (`arm64`). No runtime, no database server, and no daemons on worker machines.

## 1. Install on your coordinator machine

```sh
curl -fsSL https://takt.now/install | sh
```

The installer downloads the static binary to `~/.local/bin/takt` and runs `takt init`, which:

1. Generates a dedicated Ed25519 SSH key at `~/.ssh/takt_ed25519` (so a locked password manager never stalls your fleet).
2. Installs and starts the coordinator user service (`systemd --user` on Linux, `launchd` on macOS), listening on `~/.local/state/takt/coord.sock`.
3. Registers `local` as your first machine.
4. Installs the Takt agent skill at `~/.agents/skills/takt/SKILL.md` and prints the one-line MCP registration commands for Claude Code and Codex.
5. Lists reachable hosts from `~/.ssh/config`.

## 2. Add your other machines

Copy `~/.ssh/takt_ed25519.pub` into `~/.ssh/authorized_keys` on each machine you want to use, then add it with `takt add`:

```sh
takt add --name mac-mini carmines-mac-mini.local
takt add --name zenbook --deny-features browser zenbook.local
```

`takt add` detects the remote OS and architecture, copies the matching static `takt` binary to `~/.local/bin/takt` over SSH, runs `takt worker probe`, and registers the host:

```text
Deploying takt-darwin-arm64 (darwin/arm64) to carmines-mac-mini.local...
Added mac-mini (darwin/arm64, 10 cores, 16384 MB RAM, 5907 MB avail, features: darwin,arm64,xcode,ios-simulator,go,ruby,node)
Deploying takt-linux-amd64 (linux/amd64) to zenbook.local...
Added zenbook (linux/amd64, 24 cores, 31180 MB RAM, 17530 MB avail, features: linux,amd64,go,node,ruby,kvm)
```

Verify your fleet:

```sh
takt machines
```

## 3. Run jobs from the CLI

Run a command and block for output:

```sh
takt run --feature darwin --cwd /tmp -- 'hostname && uname -sm'
```

Submit two halves in a fail-fast group:

```sh
UNIT=$(takt submit --priority check --cores 4 --mem 4G --group check-1 --fail-fast -- go test ./... | awk '{print $1}')
LINT=$(takt submit --priority check --cores 2 --mem 1G --group check-1 --fail-fast -- golangci-lint run | awk '{print $1}')
takt wait "$UNIT" &
takt wait "$LINT" &
wait
```

Check fleet utilization, latency, and wasted machine-hours:

```sh
takt status
```

## 4. Connect your coding agents via MCP

```sh
claude mcp add takt -- ~/.local/bin/takt mcp
codex mcp add takt -- ~/.local/bin/takt mcp
```

Every MCP tool description includes the rule: *Takt queues work across your machines; it never vetoes a task.* Agents submit heavy builds and tests instead of running them inside their session or skipping verification when a machine is busy.
