---
layout: default
title: Install and Quick Start
nav_order: 3
description: Install Takt in one command, add your SSH machines, and run your first scheduled jobs.
---

# Install and Quick Start

Takt ships as a single static Go binary for Linux (`amd64`, `arm64`), macOS (`amd64`, `arm64`), Windows (`amd64`, `arm64`), and FreeBSD (`amd64`, `arm64`). No runtime, no database server, and no daemons on worker machines.

In 0.1.0, the coordinator runs on Linux and macOS (Unix domain socket + `systemd --user` or `launchd`). Windows and FreeBSD machines run the client and the SSH worker (Windows uses OpenSSH Server and Job Objects for memory and CPU limits).

## 1. Install on your coordinator machine

### Shell installer (Linux and macOS)

```sh
curl -fsSL https://takt.now/install | sh
```

### Package managers

- **macOS (Homebrew)**: `brew install crmne/tap/takt`
- **Arch Linux (AUR)**: `yay -S takt-bin`
- **Debian / Ubuntu (`.deb`)**, **Fedora / RHEL (`.rpm`)**, **Alpine (`.apk`)**, **FreeBSD (`.tar.gz`)**: download from the [GitHub Releases](https://github.com/crmne/takt/releases) page.
- **Windows (PowerShell)**: `irm https://takt.now/install.ps1 | iex`
- **Windows (Scoop)**: `scoop bucket add crmne https://github.com/crmne/scoop-bucket && scoop install takt`

The shell installer downloads the static binary to `~/.local/bin/takt` and runs `takt init`, which:

1. Generates a dedicated Ed25519 SSH key at `~/.ssh/takt_ed25519` (so a locked password manager never stalls your fleet).
2. Installs and starts the coordinator user service (`systemd --user` on Linux, `launchd` on macOS), listening on `~/.local/state/takt/coord.sock`.
3. Registers `local` as your first machine.
4. Installs the Takt agent skill at `~/.agents/skills/takt/SKILL.md` and prints the one-line MCP registration commands for Claude Code and Codex.
5. Lists reachable hosts from `~/.ssh/config`.

## 2. Add your other machines

On each worker machine (Linux, macOS, or FreeBSD), run the one-line worker installer (can also be run by an agent over SSH):

```sh
TAKT_PUBKEY="$(cat ~/.ssh/takt_ed25519.pub)" curl -fsSL https://takt.now/install | sh -s worker
```

On Windows (PowerShell):

```powershell
$env:TAKT_WORKER = "1"; $env:TAKT_PUBKEY = "ssh-ed25519 ..."; irm https://takt.now/install.ps1 | iex
```

The worker installer enables the OS SSH server (macOS Remote Login, Linux `sshd`, Windows OpenSSH Server), installs `takt`, authorizes your coordinator's public key, initializes the worker's X25519 keypair, and prints the exact `takt add` command to run on your coordinator:

```sh
takt add --name mac-mini mac-mini.local
takt add --name laptop --deny-features browser laptop.local
```

`takt add` detects the remote OS and architecture, copies the matching static `takt` binary to `~/.local/bin/takt` over SSH, runs `takt worker probe`, and registers the host:

```text
Deploying takt-darwin-arm64 (darwin/arm64) to mac-mini.local...
Added mac-mini (darwin/arm64, 10 cores, 16384 MB RAM, 5907 MB avail, features: darwin,arm64,xcode,ios-simulator,go,ruby,node)
Deploying takt-linux-amd64 (linux/amd64) to laptop.local...
Added laptop (linux/amd64, 24 cores, 31180 MB RAM, 17530 MB avail, features: linux,amd64,go,node,ruby,kvm)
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

Submit two halves in a fail-fast group (pass `--feature local` when the job reads from a local checkout):

```sh
UNIT=$(takt submit --priority check --cores 4 --mem 4G --feature local --group check-1 --fail-fast -- go test ./... | awk '{print $1}')
LINT=$(takt submit --priority check --cores 2 --mem 1G --feature local --group check-1 --fail-fast -- golangci-lint run | awk '{print $1}')
takt wait "$UNIT" &
takt wait "$LINT" &
wait
```

Check fleet utilization, latency, and wasted machine-hours:

```sh
takt status
```

## 4. Connect your coding agents (skill and MCP)

Takt embeds its version-matched skill (`SKILL.md`) inside the binary so your agents always match the Takt release you run.

### Claude Code (plugin or CLI)

The repository includes a Claude Code plugin at `plugins/claude-code` that bundles both the `takt mcp` server and the Takt skill in one install:

```sh
claude --plugin-dir /path/to/takt/plugins/claude-code
```

Or install the skill and MCP server directly:

```sh
takt skill install --agents claude
claude mcp add takt -- ~/.local/bin/takt mcp
```

### Codex

```sh
takt skill install --agents codex
codex mcp add takt -- ~/.local/bin/takt mcp
```

### Cursor and other agents

```sh
takt skill install --agents claude,codex,cursor
```

Every MCP tool description includes the rule: *Takt queues work across your machines; it never vetoes a task.* Agents submit heavy builds and tests instead of running them inside their session or skipping verification when a machine is busy.
