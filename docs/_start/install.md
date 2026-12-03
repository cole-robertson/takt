---
layout: default
title: Install Takt
nav_order: 3
redirect_from:
  - /install-and-quickstart/
description: Install Takt on each machine; the first starts your fleet, the next ones find it and join once you approve them.
---

# Install Takt

Takt is one static Go binary. One machine runs the **coordinator**, on Linux, macOS or Windows; every machine, that one included, runs a **worker** that takes jobs. Start the fleet on the computer your agents run on, or on one that stays on; [How Takt works](/how-it-works/) lists the setups.

## Before you start

On Linux, a machine that runs jobs needs Docker with Compose and buildx that your user can use. Install it first:

```sh
sudo pacman -S --needed docker docker-compose docker-buildx   # Arch
sudo dnf install moby-engine docker-compose docker-buildx      # Fedora
sudo apt install docker.io docker-compose-v2 docker-buildx     # Debian, Ubuntu
sudo systemctl enable --now docker && sudo usermod -aG docker $USER   # then log in again
```

A Mac needs nothing: Takt installs [Tart](https://tart.run) and downloads its VM images by itself. Windows 10 or 11 needs no administrator to start; Takt explains the one administrator step its VMs need when it gets there.

Each project needs an image too: a `.devcontainer/` or a `Dockerfile` with its build and test tools. Without one, Takt runs the project's jobs only on the machine that submitted them, and the machines you add sit idle. Your agents create one when a project has none (the Takt skill tells them how), and `takt run` and the dashboard say when one is missing.

## Install

On each machine, on Linux, macOS, or Windows in Git Bash:

```sh
curl -fsSL https://takt.now/install | sh
```

On Windows without Git, in PowerShell: `irm https://takt.now/install.ps1 | iex`.

The installer asks a few questions:

1. **For the whole machine.** On Linux and Windows, Takt runs as a machine-level service that starts at boot with nobody logged in, so it asks for an administrator once (sudo, or one User Account Control prompt on Windows). Answer no, or pass `--user`, to install it for you alone instead. On a Mac it installs for you by default, since macOS VMs run only from a login; `--whole-machine` runs it from boot, for Linux container jobs only.
2. **Join or start.** It looks for a fleet on your network and your tailnet, and offers to join it, to start a new fleet on this machine, or to take a join code.
3. **Approval.** Joining shows a short code, like `K7P-4QX`. Approve it on the coordinator's dashboard, or there with `takt approve K7P-4QX`, after checking it's the code this machine shows. Nobody joins without that. Requests expire after 15 minutes.
4. **This machine.** Its name, whether it runs the fleet's jobs, auto-sleep, and Interactive mode (on by default for laptops).
5. **Your agents.** Whether to teach your coding agents to use Takt (yes by default): it writes a version-matched skill for Claude Code, Codex, Cursor and agents reading `~/.agents`, and registers the MCP server with them. The summary says which agents got what; `--no-agents` skips it.

Starting a fleet makes this machine the coordinator: system services that start at boot (user services with `--user`), the slices that protect agent sessions on Linux, and this machine's own worker. On a system install, an account of its own, `takt`, runs the services and the jobs; see [Run Takt safely](/safety/#the-takt-account). The dashboard is at `http://127.0.0.1:7742`.

### Without questions

For scripts and agents:

```sh
curl -fsSL https://takt.now/install | sh -s -- --coordinator --yes     # start a fleet here
curl -fsSL https://takt.now/install | sh -s -- --fleet <name> --yes    # join the fleet found here
curl -fsSL https://takt.now/install | sh -s -- --join <code>           # join with a code from takt join-command
```

To add a machine you can reach over SSH, run `takt join <host>` on the coordinator's machine; see [Add machines](/add-machines/). `takt join-command` prints a line to paste there instead. Packages: `brew install crmne/tap/takt`, `yay -S takt-bin`, and `.deb`, `.rpm` and `.apk` files on the [releases page](https://github.com/crmne/takt/releases).

## Check the fleet

```sh
takt status
```

It lists every machine and what each still needs, with the command that fixes it. Next: [Your first job](/first-job/).

## Uninstall

```sh
takt uninstall
```

It removes Takt's services, folders, programs, and the agent skills and MCP servers it added; for a system install it asks before removing the `takt` account. On Windows it prints the PowerShell line that does it. `takt remove <machine>` on the coordinator forgets a machine and uninstalls its worker when it next connects.
