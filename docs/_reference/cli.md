---
layout: default
title: CLI
nav_order: 1
redirect_from:
  - /cli-and-mcp/
description: Takt's commands as takt help lists them, the flags of takt run, and where Takt keeps its files.
---

# CLI

The CLI and the MCP server work on every joined machine. On the coordinator's machine they use its local socket; elsewhere they reach it over TLS with the machine's worker token. `takt <command> -h` prints a command's flags.

## Jobs

```sh
takt run [flags] -- <cmd>      # run a command, stream its log, exit with its code
takt run [flags] <job>         # run a job from takt.yml
takt run --detach ...          # queue it and print its id at once
takt wait <id>                 # wait for a job and print how it ended
takt logs <id>                 # print a job's log
takt logs <id> -f              # follow it until the job ends; exit with its code
takt logs <id> --until '<re>'  # wait until a line of its log matches, then print it
takt cancel <id>               # cancel a job: TERM, then KILL 10 s later
takt status [--json]           # your jobs first, then machines and everyone's queue
takt capabilities [--json]     # what jobs can ask for, and where it runs
```

`takt run` first prints the job's id on stderr, as soon as the coordinator has it: `takt: job <id> queued (<name>); waiting here. Elsewhere: takt wait <id>, or takt logs <id> --until <regex>`. `takt run --detach` prints `<id> <state>` on stdout, as before, and the same line with how to wait on stderr. An agent that started a job waits for it with `takt wait <id>`, never by reading its harness's output file or searching `takt status`.

`takt status` lists your own jobs first, newest first: those running and queued, and the last five that ended, from your checkout (the git top level of the directory you run it in, on this machine) or, when `TAKT_SESSION` is set, from that session. Everyone else's jobs show by name, project and state, never by their command line. `takt status --json` is the whole status, unchanged.

When the coordinator runs another version of Takt than this `takt` (during a deploy), `takt` says so on stderr once per process, and once per agent session: the agent's later commands (the same `TAKT_SESSION`, or the same agent process) don't repeat it for a day.

`takt logs <id> --follow` (`-f`) prints the log as the job writes it and exits when the job ends, with its exit code (0 for a job that was over already: it prints the log and exits). `takt logs <id> --until '<regex>'` waits for a line partway through a running job, such as a dev server's ready line: it prints the first line that matches and exits 0, while the job runs on. If the job ends first, it says so with how the job ended and the end of its log, and exits 1. With `-f` too, it prints every line up to the match. To wait for a ready line, use `--until`, never a loop of `takt logs` and `sleep`.

If the agent that ran `takt run` goes away, its job is cancelled; a `--detach` job keeps running on its own. If the coordinator can't be reached at all, `takt run` runs the command here under a memory cap and says so. A coordinator that answers never makes it run here: when it refuses the job, or runs another version of Takt that doesn't understand the request (version skew, such as `unknown field`), `takt run` exits with that reason, both versions, and nothing run.

Inside a Takt job (the worker sets `TAKT_JOB_ID` in every job), `takt run` runs its command in that job, under its limits, and says so on stderr, instead of queueing a job of its own: a project's `bin/ci` that sends its steps to Takt can itself run as a Takt job. It does so only when the request asks for nothing that job may lack: a `--feature` (`darwin`, `windows`, `cuda`, `browser` and the rest), `--gpu-mem`, `--with`, `--artifact`, `--here`, `--machine` or `--detach` submits a job of its own, as outside a job. Takt puts no `takt` in container or VM jobs, so this applies where `takt` is on the job's path: `--here` jobs and jobs of a project without an image (both run in place on a machine with Takt), and images that install Takt.

| Flag | Default | Meaning |
| :--- | :--- | :--- |
| `--name` | the command | The job's name, for history, sizing and the dashboard. |
| `--priority` | `P1` | `P0` landing, `P1` checks, `P2` explore, `P3` idle. A P2 or P3 job that waits 30 minutes queues one class higher. |
| `--cores` | learned, else 1 | Cores to reserve. A CPU weight, not a cap. |
| `--mem` | learned, else 2G | Memory to reserve and cap the job at (`512M`, `4G`). |
| `--gpu-mem` | 0 | GPU memory in MB. |
| `--feature` | none | What the job needs: `darwin`, `windows`, `xcode`, `ios-simulator`, `arm64`, `amd64`, `browser` (a headless Chromium, which a container job gets from its image: install it in the project's `.devcontainer/`, not a production Dockerfile), or a GPU capability (`cuda`, `nvenc`, `vaapi`, `vulkan`, `opengl`, `rocm`, `metal`). Never a machine. |
| `--here` | off | Run on this machine, in the checkout as it is. Only for its running services or attached devices. It gets the submitting shell's graphical session (`DISPLAY`, `WAYLAND_DISPLAY`, `XDG_RUNTIME_DIR`, `DBUS_SESSION_BUS_ADDRESS` and the compositor's socket), so it can open windows there; `--env` overrides them. On Linux its Docker containers run under its memory cap and are removed when it ends ([how](/safety/#containers-a---here-job-starts)). A command that looks like a test or build, in a project with an image, naming no path outside the checkout and no local service, gets a one-line hint to leave `--here` out. |
| `--machine` | none | Run on this machine only, to test it. A machine that isn't used takes it only from the coordinator's machine. |
| `--detach` | off | Queue it and print its id at once; `takt wait <id>` waits for it. |
| `--from-hook <what>` | | Set by [the agents' hook](/agents/#the-hook) on a command it moved into a job (`command`, or a git hook and the git command that follows its checks, such as `pre-commit/commit`): the job's first line says so. |
| `--env` | none | `NAME` or `NAME=VALUE`, repeatable. Secrets go in `takt.yml`. |
| `--artifact` | none | A path, glob or folder to copy back after the job, passed or failed, repeatable. A failed job also brings back the screenshots its log names under `tmp/screenshots/` or `tmp/capybara/`, up to 10. |
| `--with` | none | Another local git repository to build against, uncommitted changes included, checked out where it sits relative to this one. Repeatable. See [takt.yml](/takt-yml/#build-against-another-local-repository). |
| `--group` | none | A group id shared by related jobs: when one fails, the others are cancelled. |
| `--supersede` | none | Cancel older queued or running jobs with this key. |
| `--no-cache` | off | Join no identical running job, and run a project's Windows setup again even if it failed before. |
| `--cwd` | current directory | The working directory. |
| `--timeout` | 3600 | Seconds. |

## Machines

```sh
takt machine set <machine> --jobs on|off            # run jobs there, or nothing (they go back to the queue)
takt machine set <machine> --auto-sleep on|off      # sleep it when idle, wake it when work needs it
takt machine set <machine> --interactive on|off     # someone uses it: keep 2 cores and 4 GB free
takt machine set <machine> --windows|--macos|--linux-vm on|off
                                                    # run those jobs there in VMs, or not
takt machine check <machine>                        # read its power settings again
takt sleep <machine>                                # put a machine to sleep now
takt wake <machine>                                 # wake a machine now
takt approve [code]                                 # let a machine join (no code: list those asking)
takt deny <code>                                    # turn a machine away
takt remove <machine>                               # remove a machine from the fleet
```

A joined machine can change its own settings; the coordinator's machine can change any machine's. A machine running the installer asks to join with a short code: check it shows the same code before you approve it. Requests expire after 15 minutes. `takt remove` revokes the machine, cancels its jobs and closes its tunnel.

## Fleet setup

```sh
takt setup [--no-agents]        # make this machine the coordinator
takt join <host> [--name <name>] [--not-used] [--host <address>] [--tunnel] [--no-agents]
                                # join another machine over SSH, in one step
takt join-command [--windows] [--not-used] [--host <address>]
                                # print the line that joins another machine
takt init                       # say how Takt runs this repo; write takt.yml
takt config migrate             # write takt.yml from this project's takt.toml
sudo takt machine setup-interactive --user $USER
                                # once, as root on Linux: containers yield too
takt drain [--cancel]           # hold new jobs and wait for running ones, for a restart
takt serve                      # run the coordinator in the foreground
takt uninstall                  # remove Takt from this machine
takt version
```

- **`takt setup`** sets up the coordinator, this machine's worker, the protective slices on Linux, and Takt's skill and MCP server for the coding agents installed here (`--no-agents` skips them). It installs for the whole machine; `--user` installs for you alone.
- **`takt join <host>`** works from the coordinator's machine, over your own SSH. It checks the host reaches the coordinator, installs Takt there with a one-time token already approved, and waits until it's online. `--tunnel` keeps a reverse SSH tunnel open from the coordinator for a host that can't reach it; `--host` names the address the host dials instead (a tailnet name, say); `--not-used` joins it with Run jobs here off, to test it with `takt run --machine <name>` first.
- **`takt join-command`** prints a one-line installer and a join code to paste on a machine instead.

## Agents

```sh
takt protect --self             # shield the calling agent session from jobs
takt agent [flags] -- <cmd>     # start an agent session in a protected scope
takt skill install|print        # install or print the agent skill, and add the agents' hook
takt hook pre-tool              # the agents' hook: send heavy shell commands to Takt
takt hook check                 # say whether the agents here run that hook
takt mcp                        # the MCP server, on stdio
```

- **`takt skill install`** writes the skill for `--agents` (`claude`, `codex`, `cursor`, `antigravity`, `agents`, or `all`, the default), and adds [the agents' hook](/agents/#the-hook) to Claude Code's `~/.claude/settings.json` and Codex's `~/.codex/hooks.json` when they are installed. `--no-hook` leaves the hook out.
- **`takt hook pre-tool`** is what Claude Code and Codex run before each shell command. It reads the hook's JSON on stdin and, when the command starts heavy work in the session, rewrites the command line to run that work as a Takt job in place (`takt run --from-hook ...`), or denies it with the `takt run` line to use where it can't rewrite it. `TAKT_HOOK=deny` in the environment, or `hook: deny` in a project's `takt.yml`, makes it deny instead of rewriting. It always exits 0 and fails open: anything it can't read runs as usual.
- **`takt hook check`** says, for Claude Code and Codex when they are installed, whether Takt's hook is in their settings and, for Codex, whether Codex has trusted it (it runs a hook only once you have; see [Trusting the hook in Codex](/agents/#trusting-the-hook-in-codex)). It exits 1 when an agent won't run the hook.

## Files

| | State | Cache (rebuildable) |
| :--- | :--- | :--- |
| Linux | `~/.local/state/takt` | `~/.cache/takt` |
| macOS | `~/Library/Application Support/takt` | `~/Library/Caches/takt` |
| Windows | `%LOCALAPPDATA%\takt\state` | `%LOCALAPPDATA%\takt\cache` |

The state holds `takt.db` (SQLite), job logs, the socket and the worker's key. The cache holds the image registry, build caches, job checkouts and VM images. `TAKT_STATE_DIR` and `TAKT_CACHE_DIR` move them; on Linux set them in `~/.config/environment.d/takt.conf`.
