---
layout: default
title: CLI and MCP reference
nav_order: 1
description: Every Takt command, the flags of takt run, and the MCP tools.
---

# CLI and MCP reference

The CLI and the MCP server work on every machine in the fleet. On the coordinator's machine they talk to it over its Unix socket (`coord.sock` in [Takt's state directory](#files)). On any other joined machine they reach it over HTTPS on port 7743 with that machine's worker token and the coordinator's pinned key, both from the worker config the join line wrote (`~/.config/takt/worker.json`). `takt join-command`, `takt remove`, `takt machine set` and `takt drain` run on the coordinator only. On a machine that hasn't joined, every command says so.

## Setup and fleet

```sh
takt setup [--no-agents]
```

Sets up this machine as the coordinator: installs and starts the coordinator user service (`systemd --user` on Linux, `launchd` on macOS), sets up the protected `takt.slice` slices on Linux, and teaches the coding agents installed here to use Takt: their skill, and Takt's MCP server where their CLI or `mcp.json` takes one (see [Your coding agents](/install-and-quickstart/#4-your-coding-agents); `--no-agents` skips it). Then it joins this machine's own worker.

```sh
takt uninstall
```

Removes Takt from this machine: its services, files, the agent skills and MCP servers it added, and its program on Linux and macOS; on Windows it prints the PowerShell line that does. See [Uninstall](/install-and-quickstart/#5-uninstall).

```sh
takt init
```

Inside a git repository: says how its jobs run (its devcontainer or Dockerfile, or `--here` when it has neither) and writes a commented `takt.yml` when there is none.

```sh
takt serve [--web 127.0.0.1:7742] [--link :7743]
```

Runs the coordinator in the foreground: the Unix socket for the CLI and MCP, the dashboard on `--web`, and the port workers dial in on (`--link`). `TAKT_STATE_DIR` moves its state and `TAKT_CACHE_DIR` its registry (see [Files](#files)).

```sh
takt approve [code]
takt deny <code>
takt join <host> [--name <name>] [--not-used] [--host <address>] [--tunnel [--tunnel-port <port>]] [--user] [--no-agents]
takt join-command [--windows] [--not-used] [--host <address>]
takt remove <machine>
```

A machine that runs the installer finds this coordinator on the network or the tailnet and asks to join, showing a short code; `takt approve` lists those asking, `takt approve <code>` lets one in (check the machine shows the same code) and `takt deny <code>` turns it away. The dashboard shows the same requests with Approve and Deny. Requests expire after 15 minutes.

`takt join <host>` joins another machine over SSH in one step, from any machine in the fleet: it checks over the person's own `ssh` (their config, keys and agent) that the host reaches the coordinator, then runs the one-line installer there with a one-time token it never prints, already approved, and waits until the machine is online and says what it can run. It works for Linux and macOS hosts, and Windows hosts with OpenSSH (it uses the PowerShell line there). `--name` defaults to the host's short name; `--host` is the coordinator address the host dials (a tailnet name, or a public or tunnel address, for a VPS); `--not-used` joins it with Run jobs here off. `--tunnel` joins a host that can't reach the coordinator through a reverse SSH tunnel the coordinator keeps open from its machine, with a key of its own restricted on the host to listening on `127.0.0.1:<--tunnel-port>` (7743); without it, a failed check offers the tunnel on a terminal. SSH is optional:

`takt join-command` prints a one-line installer with a fresh token, and a join code the installer takes (`--join <code>`), for Linux and macOS and, in PowerShell, for Windows (`--windows` prints only that one); run it on a machine to join it. Add `--name <name>` at the end of the sh line (`-Name <name>` in PowerShell) to choose the machine's name. `--not-used` joins the machine with Run jobs here off, set in the same step that first records it, so no fleet job lands there before you test it with `takt run --machine`. `--host` puts a coordinator address first, for a tunnel or a tailnet: the line fetches the installer from it and the worker tries it first (`--host 100.64.0.7`, or with a port, `--host tunnel.example:443`).

`takt remove` revokes a machine's token and cancels its running jobs. Its worker uninstalls itself when it next connects: its service, Takt's slices, files and caches, and the containers, images and volumes Takt made in Docker. It keeps the base images Takt's builds pulled and Docker's build cache, which other projects may share (`docker image prune -a` and `docker builder prune` remove what nothing uses), and on a Mac, Tart and its images in `~/.tart`. See [Machines](/machines/).

`takt status` lists every machine with its state (online, getting ready, stopped since, asleep since, offline since, waiting for login), OS and architecture, cores and memory, plus anything it still needs and the command that fixes it, then the running and queued jobs.

```sh
takt capabilities [--json]
```

What the fleet can run, by what a job can ask for: plain jobs (`any`) and each feature Takt knows (`linux`, `darwin`, `xcode`, `ios-simulator`, `windows`, `amd64`, `arm64`, `docker`, `kvm`, `browser` and the GPU capabilities). For each one:

- **available**: the machines that run it now, online and ready, or asleep with auto-sleep on (Takt wakes them for the job).
- **possible**: the machines that could once something changes, with the reason and the command: a setting (`takt machine set workstation --windows on`), a machine not used for jobs (`takt machine set laptop --jobs on`, or the dashboard's ⋯ menu → Run jobs here), one offline or waiting for login, one that needs setup (the fix its note gives), or one getting ready by itself (an image downloading or building).
- **unavailable**: why no machine ever can, e.g. `cuda: no machine has an NVIDIA GPU`.
- **at most**: the most cores, memory and GPU memory one job asking for it gets on those machines.

```text
windows        available: win
               possible:  workstation: Windows VMs are off; run takt machine set workstation --windows on
               at most:   24 cores, 54 GB memory
rocm           unavailable: no machine has an AMD GPU that ROCm supports
```

`--json` prints what the MCP `capabilities` tool returns. A job that asks for features no machine can ever have (on its own or together) is refused at submit with the reason, and so is one that asks for more memory than any machine that can run it will ever give one job: its RAM less the memory Takt keeps free there (5% of it, 512 MB to 2 GB, or 4 GB in Interactive mode), the same numbers the dashboard and placement use, or a Docker VM's memory. One that a setting would let run waits, and its wait reason names the setting and the command (`needs darwin: macOS VMs are off on mini (takt machine set mini --macos on)`).

```sh
takt sleep <machine>
takt wake <machine>
takt machine set <machine> --auto-sleep on|off
```

Put a machine to sleep, wake it with a Wake-on-LAN packet (waiting up to 3 minutes for it), or let Takt sleep it after 30 idle minutes and wake it when queued work needs it. A joined machine can set its own auto-sleep; the coordinator's machine can set any machine's.

```sh
takt machine set <machine> --interactive on|off
```

Interactive: someone is using this machine; Takt keeps 2 cores and 4 GB free and runs jobs at the lowest priority. In detail, Takt keeps 2 of its cores (1 on a machine with 4 or fewer) and 4 GB of memory unbooked for them, stops overcommitting its cores once measured CPU reaches the rest's share, and runs jobs there at the lowest CPU and IO priority (on Linux, a CPU and IO weight of 1 for `takt-jobs.slice` and, once `takt machine setup-interactive` ran, for `takt-containers.slice`, and nice 19 for jobs in place). It takes effect at once, for the jobs already running too: the machine's worker sets the slices' weights as soon as it is told. It is on by default for laptops (a machine with a battery) and off for the rest, until someone sets it. A joined machine can set its own; the coordinator's machine can set any machine's. `takt status` marks the machines in Interactive mode with `interactive`.

```sh
sudo takt machine setup-interactive --user <user>
```

Once per Linux machine, as root: makes `takt-containers.slice`, the system slice Takt starts its job containers in, and a polkit rule that lets `<user>` (the user Takt's worker runs as) change that slice's weights without a password, so container jobs yield in Interactive mode too. Run as another user, it prints the command with the path of your `takt`. See [containers in Interactive mode](/machines/#containers-in-interactive-mode).

```sh
takt machine check <machine>
```

Read a machine's power settings again now, after fixing what kept it from sleeping or waking, and say whether it can auto-sleep. Takt also reads them again on its own at least every 2 minutes.

```sh
takt machine set <machine> --jobs on|off
```

Turn Run jobs here off or on for a machine (in its ⋯ menu on the dashboard). Stopping takes effect at once: the jobs running there are stopped and go back to the queue under the same id, with no failure or retry counted, and run on another machine with room. Jobs only that machine can run wait until it is used again. Takt neither sleeps nor wakes a stopped machine. With no machine, on a joined machine, it acts on that machine. Another joined machine can't stop it; the coordinator's machine can stop any. The MCP `status` tool shows each machine's `state` (`stopped`) and, since when, `paused_since`. See [Machines](/machines/#use).

```sh
takt machine set <machine> --windows on|off
takt machine set <machine> --macos on|off
takt machine set <machine> --linux-vm on|off
```

What a machine runs besides containers: Windows VMs (Linux on x86_64 with KVM; off unless turned on), macOS VMs and the Linux VM for container jobs (a Mac, on unless turned off; Windows with WSL 2, off unless turned on). Turning Windows VMs off stops a Windows image build or download there and deletes that machine's Windows image. A machine that can't have one says why. Agents can turn these on through the MCP `machine_setting` tool. A joined machine can set its own; the coordinator's machine can set any machine's. The dashboard has the same toggles in each machine's ⋯ menu. See [What a machine runs](/machines/#what-a-machine-runs).

```sh
takt drain
takt drain --cancel
```

Stops starting new jobs and waits until none are running, so the coordinator is safe to restart. The hold ends with the restart; without one, the coordinator starts jobs again by itself 10 minutes after it drained, at once when the drain is given up (Ctrl-C) before it finishes, or with `takt drain --cancel`.

```sh
takt version
```

Prints this build's version; `takt status` shows the coordinator's too.

## Running jobs

```sh
takt run [flags] -- <command>
takt run [flags] <job>
takt run --detach [flags] -- <command>
```

`takt run` queues the job, waits, streams its log and exits with the job's exit code. If the agent that ran it goes away, the job is cancelled. With `--detach` it prints `<job-id> <state>` at once, and the job keeps running on its own; `takt wait <id>` waits for it.

`<job>` is a job named in the project's [`takt.yml`](/takt-yml/): one word with no `--` before it. Any other word is a command. Flags you give win over the job's keys.

If the coordinator can't be reached, `takt run` runs the command on this machine under a memory cap and says so.

| Flag | Default | Description |
| :--- | :--- | :--- |
| `--name` | normalized command | The job's name, in history, `takt status` and the dashboard. Repeated names are sized from their past runs |
| `--priority` | `P1` | `P0` (landing), `P1` (checks), `P2` (explore), `P3` (idle). `ship`, `check`, `explore` and `idle` also work. A `P2` or `P3` job that has waited 30 minutes queues one class higher |
| `--cores` | from history, else 1 | CPU cores to reserve |
| `--mem` | from history, else 2G | Memory to reserve and cap the job at (`512M`, `8G`) |
| `--gpu-mem` | `0` | GPU memory in MB |
| `--feature` | none | What the job needs, comma-separated, never a machine: `darwin` (a fresh macOS VM), `xcode`, `ios-simulator`, `windows` (a Windows machine, or a fresh Windows 11 VM; the command goes to `cmd.exe` as it is), `arm64`, `amd64`, or a GPU capability (`cuda`, `nvenc`, `vaapi`, `vulkan`, `opengl`, `rocm`, `metal`; plain `gpu` still means `cuda`, with a note). A machine name is refused |
| `--here` | off | Run on this machine, in the working directory as it is, capped at `--mem`. Only for this machine's running services (a dev server, the local database, a browser against the local app) or attached devices. It also gets the graphical session of the shell that submitted it, when set (`DISPLAY`, `WAYLAND_DISPLAY`, `XAUTHORITY`, `XDG_RUNTIME_DIR`, `DBUS_SESSION_BUS_ADDRESS`, `XDG_SESSION_TYPE`, `XDG_CURRENT_DESKTOP`, `XDG_SESSION_DESKTOP` and the compositor's socket: `HYPRLAND_INSTANCE_SIGNATURE`, `SWAYSOCK`, `NIRI_SOCKET`, `I3SOCK`), so it can open windows on that desktop; `--env` overrides any of them, and no other job gets them |
| `--machine` | none | Run on this machine only, to test it. A machine that is not used (Run jobs here off) takes such a job only from the coordinator's machine; from anywhere else it is refused with what to do. Jobs otherwise say what they need, never a machine |
| `--cwd` | current directory | The directory to run from |
| `--env` | none | A plain environment variable, `NAME` or `NAME=VALUE` (repeatable). Secrets go in `takt.yml` |
| `--artifact` | none | A path or glob to copy back to the working directory after the job (repeatable) |
| `--with` | none | Another local git repository the job builds against (repeatable): shipped with its uncommitted changes and checked out where it sits relative to the job's own, so relative paths between them resolve. See [Build against another local repository](/takt-yml/#build-against-another-local-repository) |
| `--group` | none | A group ID shared by related jobs: when one fails, Takt cancels the others |
| `--supersede` | none | Cancel older queued or running jobs with the same key |
| `--timeout` | `3600` | Timeout in seconds |

An identical job already queued or running (same command, commit, needs and environment) is joined rather than run twice.

```sh
takt wait <job-id>
takt logs <job-id>
takt cancel <job-id>
takt status [--json]
```

`takt wait` blocks until a job ends and exits with its exit code. `takt status` shows machines (reserved and real free memory), running and queued jobs with why each waits, submit-to-result p50 and p90, and wasted machine-hours by cause.

## Agent sessions

```sh
takt protect --self
takt agent [--name NAME] [--mem-high 12G] [--mem-max 16G] -- <command>
takt skill install [--agents claude,codex,cursor]
takt skill print
```

`takt protect --self` moves the calling agent session into its own scope in `takt-agents.slice` on Linux, so a runaway job is stopped before the session is. `takt agent` starts a command that way. Both write the slices first if the machine doesn't have them, and say what it can't apply. `TAKT_SESSION`, when set, names the session in job listings (for example a terminal pane, when one agent runs in several). `takt skill install` writes the version-matched skill for your agents.

## MCP tools

Start the stdio MCP server with `takt mcp`. Every tool that runs work says: *Takt queues work across your machines; it never vetoes a task.*

| Tool | What it does |
| :--- | :--- |
| `run` | Queue a job: `command`, or `job` (a job named in `takt.yml`), with `work_dir`, `name`, `cores`, `mem_mb`, `gpu_mem_mb`, `features`, `here`, `priority`, `env`, `artifacts`, `with`, `group_id`, `supersede_key`, `timeout_sec`. Returns the result inline if the job ends within 10 seconds, otherwise `job_id` and `state`. |
| `wait` | Block until `job_id` ends; returns exit code, machine, duration, peak memory and the last 60 lines of its log. |
| `status` | Fleet snapshot: machines (state, OS, features, resources, what each still needs), running and queued jobs, latency, and wasted machine-hours. |
| `logs` | The last `lines` (default 100) of a job's log. |
| `cancel` | Cancel a `job_id`, or every job in a `group_id`. |
| `capabilities` | What the fleet can run, as `takt capabilities --json`: for each capability the machines that run it now, the ones that could after a change (with `setting` when an agent may turn it on, or `ask_user` when only the person can: a machine not used for jobs, offline, waiting for login or needing setup), and why none can. Agents check it before submitting a job with special needs. |
| `machine_setting` | Turn a machine's `windows`, `macos` or `linux_vm` setting on or off (`machine`, `setting`, `on`). Agents turn one on when a job needs it; off only when the user asks. Whether a machine runs jobs at all, Interactive and auto-sleep stay the person's. The coordinator logs the change as `from MCP (<client> in <directory>)`, or with `TAKT_SESSION` when set. |
| `sleep`, `wake` | Put a machine to sleep, or wake it. |
| `protect` | Protect the calling agent session, like `takt protect --self`. |

## Files

Takt keeps its files in two directories, each where the OS expects it:

| | State: what Takt can't rebuild | Cache: what it can |
| :--- | :--- | :--- |
| Linux | `$XDG_STATE_HOME/takt` (`~/.local/state/takt`) | `$XDG_CACHE_HOME/takt` (`~/.cache/takt`) |
| macOS | `~/Library/Application Support/takt` | `~/Library/Caches/takt` |
| Windows | `%LOCALAPPDATA%\takt\state` | `%LOCALAPPDATA%\takt\cache` |

A machine that already keeps its state in `~/.local/state/takt` goes on using it.

In the state directory:

- `takt.db`: the coordinator's SQLite database.
- `coord.sock`: the socket the CLI and MCP use on the coordinator's machine.
- `logs/<job-id>.log`: job logs.
- `worker.key`: a worker's key for sealed secrets.

In the cache directory: the coordinator's image registry (`registry`), each project's build and package caches (`cache/<project>`), clones and job checkouts (`mirrors`, `worktrees`), and VM images (`images`). Before a job uses the build caches, a Linux worker removes the least recently used ones (never one a running job uses, or one used in the last 3 hours) until 15% of the cache directory's disk is free. On macOS and Windows, build caches are Docker volumes in Docker's own VM.

**`TAKT_CACHE_DIR` moves the cache directory**, for example to a bigger disk, and `TAKT_STATE_DIR` moves the state. Set them where every Takt process sees them: on Linux in `~/.config/environment.d/takt.conf` (`TAKT_CACHE_DIR=/data/takt`), which systemd gives its user services and the jobs they start, then restart `takt.service` or `takt-worker.service`. Nothing moves the old files: move them yourself while Takt is stopped, or let Takt build them again.

Other files:

- `~/.local/bin/takt`: the one binary, on the coordinator and every worker.
- `~/.config/takt/worker.json`: a joined machine's coordinator addresses, pinned key and token, for its worker and its CLI and MCP.
- `~/.config/takt/canary.jobs`: an operator's canary jobs for `script/canary` (see `script/canary.jobs.example`).
- `~/.config/systemd/user/takt*.slice`: the slices jobs and agent sessions run in, on Linux.
