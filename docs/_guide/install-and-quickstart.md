---
layout: default
title: Install and quick start
nav_order: 3
description: Install the coordinator, join your other machines with one line, and run your first jobs.
---

# Install and quick start

Takt is one static Go binary. One machine runs the coordinator; every other machine runs a worker that dials in to it. The coordinator runs on Linux, macOS or Windows.

## 1. Install Takt on each machine

On Linux, a machine that runs jobs needs Docker with Compose and buildx that your user can use. Install it first, so Takt's services start with the `docker` group:

```sh
sudo pacman -S --needed docker docker-compose docker-buildx   # Arch
sudo dnf install moby-engine docker-compose docker-buildx      # Fedora
sudo apt install docker.io docker-compose-v2 docker-buildx     # Debian, Ubuntu
sudo systemctl enable --now docker
sudo usermod -aG docker $USER   # then log out and back in
```

Then, on Linux, macOS, or Windows in Git Bash:

```sh
curl -fsSL https://takt.now/install | sh
```

On Windows without Git, in PowerShell: `irm https://takt.now/install.ps1 | iex`.

The installer puts `takt` in your user's directory with no administrator (`~/.local/bin`, or `%LOCALAPPDATA%\takt\bin` on Windows) and on your PATH, then asks a few questions:

1. **For the whole machine.** On Linux and Windows it says that Takt will run as a machine-level service (see [For the whole machine](#for-the-whole-machine)) and asks for an administrator once: sudo on Linux and macOS (or pkexec's password window on a Linux desktop; `takt setup` offers both), one User Account Control prompt on Windows. Answer no, or pass `--user` (`TAKT_USER=1` for `install.ps1`), to install for you alone with no administrator.
2. **Join or start.** It looks for a Takt fleet on your network (the coordinator advertises itself as `_takt._tcp`) and on your tailnet, and offers to join it, to start a new fleet on this machine, or to take a join code.
3. **Approval.** Joining shows a short code, like `K7P-4QX`. Approve it on the coordinator's dashboard (a banner says "laptop wants to join") or there with `takt approve K7P-4QX`, after checking it is the code this machine shows. Nobody joins without that, and the machine pins the coordinator's key as a join line does.
4. **This machine.** Its name, whether it runs the fleet's jobs, auto-sleep where it can be woken, Interactive mode (on by default for laptops), and whether to teach your coding agents to use Takt (its skill and MCP server, in your own home even on a system install, see [Your coding agents](#4-your-coding-agents)). It ends with a summary and the dashboard's address.

Starting a new fleet makes this machine the coordinator: system services that start at boot (with `--user`, a user service: `systemd --user` with lingering on Linux, `launchd` on macOS, a Scheduled Task on Windows), the `takt.slice` slices that keep agent sessions safe from jobs on Linux, the agent skill, and this machine's own worker. On a Mac it installs Tart. On Windows it also installs what Windows jobs and VMs need, with one administrator step it explains first (see [Windows](/machines/#a-windows-machine-of-your-own)). On Linux without a systemd user manager (a container, or WSL without systemd) it says to keep `takt serve` running yourself, then to run `takt setup` again.

For scripts and agents, with no questions: `curl -fsSL https://takt.now/install | sh -s -- --coordinator --yes` starts a fleet, and `sh -s -- --join <code>` joins with the code `takt join-command` prints on the coordinator (Windows: `$env:TAKT_JOIN = '<code>'` before `irm ... | iex`). `takt join-command` also prints a one-line installer that joins a headless or cloud machine over ssh.

The coordinator listens on a Unix socket for the CLI and MCP, on port 7743 for workers, and serves a live dashboard on `http://127.0.0.1:7742`. Package managers: `brew install crmne/tap/takt` on macOS, `yay -S takt-bin` on Arch, and `.deb`, `.rpm` and `.apk` packages on the [GitHub releases](https://github.com/crmne/takt/releases) page; run `takt install-wizard` after them.

### For the whole machine

On a Mac Takt installs per user unless you ask for the whole machine (`--whole-machine`): macOS VMs run only from a login, and a Mac set up for the whole machine runs Linux container jobs only (see [Macs](/machines/#macs)).

By default Takt runs as a machine-level service, so a machine needs no login: reboot it and Takt is on, and headless boxes and cloud VMs just work.

- A system account `takt` runs the services and the jobs, and owns Takt's state (`/var/lib/takt/state`), caches (`/var/cache/takt`) and programs (`/usr/local/lib/takt`, with `/usr/local/bin/takt` pointing there). Jobs never run as you, so a job can't read your home.
- You (the person who ran the installer) are in the group `takt`. Your agents reach the coordinator over its socket as before; it lets you in by who you are, so even sessions started before the install work. A `--here` job runs as you, in your checkout (the installer adds a sudo rule for exactly that). Add someone else with `sudo takt system add-user <name>`.
- On Linux, `takt.service` and `takt-worker.service` are system units in `takt.slice`. The jobs' own scopes and libvirt's session for Windows VMs live in the `takt` account's user manager, which runs from boot (it lingers), in its `takt-jobs.slice`; container jobs run in `takt-containers.slice`. Your agent sessions stay in your `takt-agents.slice`.
- An existing per-user install of yours stays as it is when the installer runs again; `sudo takt setup` (on Windows, the line `takt setup` prints) moves it in place: its services stop and go, and its worker key, token, machine name, settings, the coordinator's database, the caches (a cache on a disk of its own, which `TAKT_CACHE_DIR` pointed at in the install's units, its environment or `~/.config/environment.d`, stays where it is and becomes the account's; one in your home moves: renamed on the same file system, copied by reflinks across btrfs subvolumes or APFS volumes (instant, no extra space), else copied after you say yes, or with `--copy-cache`; it never starts empty without saying so) and the builds the coordinator serves move to the system folders. Let running jobs finish first (`takt drain`): a job that runs during the move loses its result.
- `takt setup --cache <dir>` puts Takt's cache (images, build caches, VM images) in a folder of your choice, on a bigger or faster disk.
- Updates work as before: the `takt` account owns its programs and replaces them with an atomic rename. The people the install names may deploy builds and restart Takt's services without a password, in the sessions they have now: ACLs give them the programs and builds folders and the worker's config, and a polkit rule names them (macOS: ACLs, and restarting the daemons needs sudo; Windows: folder ACLs and an entry in each service's DACL). Group `takt` gives the same from their next login.

Without an administrator, `--user` (on the installer, `takt setup` or the join line) sets Takt up for you alone, as before: user services with lingering on Linux, a launchd agent on macOS, Scheduled Tasks on Windows. Those start only once you have logged in (Linux: at boot, through lingering). A container without systemd gets that per-user install by itself.

### Add machines

From any machine in the fleet, join another one you can `ssh` to:

```sh
takt join gpubox.local
takt join vps-1 --host workstation.tailnet-name.ts.net   # a VPS dials the coordinator over the tailnet
takt join vps-1 --tunnel                                   # or through an SSH tunnel the coordinator keeps open
```

It checks that the host reaches the coordinator, installs Takt there for the whole machine (sudo asks for your password there once, over the same ssh; `--user` installs it for your login there alone) with a join that needs no approval (you run the fleet), waits until it is online and says what it can run. It uses your own SSH config and keys, and works for Linux, macOS, and Windows hosts with OpenSSH. Without SSH, run the installer on the machine (it finds the fleet and you approve it), or paste the line `takt join-command` prints.

Workers dial out to the coordinator, so a machine outside your network (a VPS) needs a way to reach it. When it can't, `takt join` offers a reverse SSH tunnel (`--tunnel` asks for one): the coordinator puts a key of its own on the host, allowed only to listen on the host's `127.0.0.1:7743` (no shell, no pty), keeps `ssh -N -R` open from its machine (its service, as the `takt` account on a system install) with keepalives, reconnecting when it drops, and the worker dials that end. It needs no tailnet and no port open at home; the machine's card says it is reached through the tunnel, and `takt remove` closes it once the worker has uninstalled (which takes the key back out). For machines you keep, a tailnet such as Tailscale is the better path (`--host <the coordinator's tailnet name>`). You can also open the coordinator's port 7743 to the internet and join with `--host <public address>`: every worker pins the coordinator's key and needs a one-time join token, so a stranger can't join or read jobs, but the port then answers anyone with the installer, the Takt builds it serves, and the TLS handshake.

## 2. Check the fleet

```sh
takt status
```

It lists every machine and what each still needs, with the command that fixes it. See [Machines](/machines/) for networks, removing a machine, and sleep and wake.

## 3. Run jobs

From a project directory:

```sh
takt run --name "myapp: tests" -- bin/rails test
```

Takt snapshots your checkout, uncommitted changes included, and runs the command in the project's own image (its `.devcontainer/` or root `Dockerfile`) on whichever machine has the most room. `takt run` streams the log and exits with the job's exit code.

Say what a job needs, never which machine:

```sh
takt run --name "myapp: ios" --feature xcode -- xcodebuild test
takt run --name "film: render" --gpu-mem 8000 -- script/render
```

Run a split suite as a group, so one half failing stops the other:

```sh
UNIT=$(takt run --detach --group check-1 -- go test ./... | awk '{print $1}')
LINT=$(takt run --detach --group check-1 -- golangci-lint run | awk '{print $1}')
takt wait "$UNIT" & takt wait "$LINT" & wait
```

Name the jobs a project runs often in a [`takt.yml`](/takt-yml/), then run them with `takt run test`.

Check the fleet, the queue, and wasted machine-hours:

```sh
takt status
```

A project with no image runs its jobs `--here`, on the submitting machine in the checkout as it is, and Takt says so. Add a Dockerfile with the project's tools to run them on any machine.

## 4. Your coding agents

Every install teaches the coding agents it finds on that machine to use Takt: the installer's wizard (it asks once, yes by default), `takt join`, a join line, and `takt setup`. For each agent installed there, found by its folder or its program, it writes Takt's skill (`SKILL.md`, the one built into this Takt, so it always matches), and registers Takt's MCP server (`takt mcp`) where it can:

| Agent | Skill | MCP server |
|---|---|---|
| Claude Code | `~/.claude/skills/takt` | `claude mcp add --scope user takt -- <takt> mcp`, when `claude` is on the PATH |
| Codex | `~/.codex/skills/takt`, `~/.agents/skills/takt` | `codex mcp add takt -- <takt> mcp`, when `codex` is on the PATH |
| Cursor | `~/.cursor/skills/takt` | an entry in `~/.cursor/mcp.json` |
| Others reading `~/.agents` | `~/.agents/skills/takt` | |

It leaves an MCP server named `takt` that is there already, an update rewrites the skill with the new one, and `takt uninstall` (or `takt remove` of a joined machine) takes back exactly what it added. The summary says which agents got what. `--no-agents` skips all of it (`sh -s -- --no-agents`, `takt setup --no-agents`, `takt join <host> --no-agents`; on Windows `$env:TAKT_NO_AGENTS = '1'`).

To do it by hand, or for an agent installed later: `takt skill install --agents claude,codex,cursor` writes the skill, and the commands in the table add the server. The repository also has a Claude Code plugin at `plugins/claude-code` with both.

Every MCP tool description says: *Takt queues work across your machines; it never vetoes a task.* Agents submit heavy builds and tests instead of running them in their session, or skipping them when a machine is busy.

## 5. Uninstall

```sh
takt uninstall
```

For the whole machine (sudo once), it stops and removes the services and units, the sudo and polkit rules, Takt's folders and programs, the agent skills, and the `takt` account (it asks; `--keep-account` or `--remove-account` say so up front). Docker's images stay, and it says so.

Per user, on Linux and macOS it stops and removes the coordinator's and the worker's services (and on Linux the `takt.slice` slices), Takt's state, caches and config, the agent skills `takt setup` installed, and `takt` itself when it lives in your home (a package manager's `takt` is the package manager's to remove). A `takt serve` you started yourself must stop first; it says so. On Windows it prints the PowerShell line that removes the Scheduled Tasks, `%LOCALAPPDATA%\takt`, `%APPDATA%\takt`, the skills and the PATH entry, since `takt.exe` touches no Scheduled Task itself. A coordinator forgets a machine with `takt remove <machine>`, which also uninstalls that machine's worker when it next connects.
