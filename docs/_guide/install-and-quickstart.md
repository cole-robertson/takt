---
layout: default
title: Install and quick start
nav_order: 3
description: Install the coordinator, join your other machines with one line, and run your first jobs.
---

# Install and quick start

Takt is one static Go binary. One machine runs the coordinator; every other machine runs a worker that dials in to it. The coordinator runs on Linux, macOS or Windows.

## 1. Install the coordinator

On Linux, every machine that runs jobs needs Docker with Compose and buildx that your user can use, and the coordinator's machine runs jobs too. Install it first, so Takt's services start with the `docker` group:

```sh
sudo pacman -S --needed docker docker-compose docker-buildx   # Arch
sudo dnf install moby-engine docker-compose docker-buildx      # Fedora
sudo apt install docker.io docker-compose-v2 docker-buildx     # Debian, Ubuntu
sudo systemctl enable --now docker
sudo usermod -aG docker $USER   # then log out and back in
```

Then install Takt, on any of the three (on Windows in Git Bash):

```sh
curl -fsSL https://takt.now/install | sh
takt setup
```

The installer puts `takt` in your user's directory with no administrator, `~/.local/bin` on Linux and macOS and `%LOCALAPPDATA%\takt\bin` on Windows, and on your PATH (on Windows in your user's PATH, for every new window). On Windows without Git, `irm https://takt.now/install.ps1 | iex` in PowerShell does the same. `takt setup`:

1. installs and starts the coordinator as a user service (`systemd --user` on Linux, `launchd` on macOS); on Linux it turns on lingering (`loginctl enable-linger`), so the coordinator keeps running after you log out and starts at boot,
2. on Linux, writes and starts the `takt.slice` systemd user slices that keep agent sessions safe from jobs, and says what this machine can't apply (for example systemd-oomd not running) with the command that fixes it (see [protecting agent sessions](/machines/#protecting-agent-sessions)),
3. installs the Takt skill for your coding agents,
4. prints the commands that add Takt's MCP server to Claude Code and Codex,
5. joins this machine's own worker to the coordinator, over loopback, so this machine runs jobs like every other.

On Windows, `takt.exe` never registers a program to run at logon itself (Windows Defender treats that as malware), so `takt setup` prints the PowerShell line that starts the coordinator at each logon as a Scheduled Task of yours; run it in a PowerShell that isn't elevated, then run `takt setup` again, and it prints the line for this machine's worker the same way. Both tasks run `takt-worker.exe`, Takt's windowless build, which keeps `takt serve` (or the worker) running with no window; the coordinator logs to `%LOCALAPPDATA%\takt\state\coordinator.log`. On Linux without a systemd user manager (a container, or WSL without systemd) nothing would start a service, so `takt setup` says to run `takt serve` yourself and keep it running (under your init system, or in tmux), then to run `takt setup` again, which joins this machine and says to keep `takt worker serve` running the same way. On a Mac, the coordinator is a launchd agent, `takt setup` installs Tart for this user as the join line does, and this Mac's worker runs its jobs in Tart VMs like any Mac's. A `--here` job runs in place on any OS; where there is no systemd user session (a Mac, a container) it runs as a plain process with no memory cap, and says so.

The coordinator listens on a Unix socket for the CLI and MCP (Windows has them too), on port 7743 for workers, and serves a live dashboard on `http://127.0.0.1:7742`. The CLI and MCP reach it through that socket on the coordinator's machine, and over port 7743 with the worker's token on every machine that has joined.

Package managers: `brew install crmne/tap/takt` on macOS, `yay -S takt-bin` on Arch, and `.deb`, `.rpm` and `.apk` packages on the [GitHub releases](https://github.com/crmne/takt/releases) page.

## 2. Join your other machines

On the coordinator:

```sh
takt join-command
```

Run the line it prints on each machine you want to add, in a terminal there or over ssh (`ssh gpubox.local '<line>'`). The machine installs `takt` from the coordinator (which fetches the build for another OS or architecture from its own release the first time one joins), starts its worker and dials in. Then check the fleet:

```sh
takt status
```

A Linux machine needs Docker before it joins, as in step 1; if it joined without, `takt status` names what's missing and the command that fixes it. A Mac needs nothing: the installer adds Tart, and the Mac downloads its VM images by itself. See [Machines](/machines/) for networks, removing a machine, and sleep and wake.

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

## 4. Connect your coding agents

Takt embeds its skill (`SKILL.md`) in the binary, so your agents always get the one that matches the Takt you run.

### Claude Code

The repository has a Claude Code plugin at `plugins/claude-code` with the MCP server and the skill:

```sh
claude --plugin-dir /path/to/takt/plugins/claude-code
```

Or install them on their own:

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

Every MCP tool description says: *Takt queues work across your machines; it never vetoes a task.* Agents submit heavy builds and tests instead of running them in their session, or skipping them when a machine is busy.

## 5. Uninstall

```sh
takt uninstall
```

On Linux and macOS it stops and removes the coordinator's and the worker's services (and on Linux the `takt.slice` slices), Takt's state, caches and config, the agent skills `takt setup` installed, and `takt` itself when it lives in your home (a package manager's `takt` is the package manager's to remove). A `takt serve` you started yourself must stop first; it says so. On Windows it prints the PowerShell line that removes the Scheduled Tasks, `%LOCALAPPDATA%\takt`, `%APPDATA%\takt`, the skills and the PATH entry, since `takt.exe` touches no Scheduled Task itself. A coordinator forgets a machine with `takt remove <machine>`, which also uninstalls that machine's worker when it next connects.
