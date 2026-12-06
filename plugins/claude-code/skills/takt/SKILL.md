---
name: takt
description: Use before running any test (even one file), build, browser, server, render or eval. Takt runs them across your machines instead of in the agent session.
license: AGPL-3.0-only
metadata:
  version: "0.1.2"
---

# Work with Takt

Takt runs heavy work on whichever of your machines fits, and tells you when it is done. It queues work and never vetoes it: a busy fleet means wait for the result, never skip verification.

## First: make sure the project has an image

A project's image is a `.devcontainer/`, a root `Dockerfile`, or `image:` in `takt.yml`. **Without one, Takt can run the project's jobs only on the machine you are on, and the person's other machines sit idle.** Takt's session hook says at the start of each session whether the project has one, and `takt run` and the pre-tool hook say so when a job runs without one. Without the session hook, check yourself before you run any work. If the project has none, create one before anything else:

- `.devcontainer/devcontainer.json` with `{ "build": { "dockerfile": "Dockerfile" } }`, and `.devcontainer/Dockerfile` with the project's build and test tools: its toolchain, system libraries, and the browsers and linters its tests use. Tools only: the checkout is mounted at run time.
- Make it build on both amd64 and arm64: multi-arch base images, and downloads picked by architecture (`ARG TARGETARCH`, or `uname -m`), never a hardcoded `x86_64` or `amd64` URL.
- Never put test-only tools (browsers, linters) in a production root `Dockerfile`: the devcontainer is where they go.
- Check it with one job (`takt run --name "<project>: image" -- true`) and tell the person it is there to commit.

Keep `--here` only for jobs that truly need this machine: its display, its GPU, its running services or the devices plugged into it.

Takt's session hook (Claude Code, Codex) protects your session when it starts, so a runaway job is stopped before your session is. Without the hook, run `takt protect --self` (or the MCP `protect` tool) at the start of a session.

## Send heavy work to Takt, never run it in your session

Tests, builds, browsers, renders and evals go through `takt run` (or MCP `run`), with a clear `--name`:

```sh
takt run --name "Chat with Work: upload test" -- bin/rails test test/system/upload_test.rb
takt run --name "ZapFast: clippy" -- cargo clippy --workspace --locked
```

In your session: reading, searching, git, and a command that starts nothing else and ends in seconds. Everything else goes through Takt, however few files it names: any test runner (one file of `bin/rails test`, `rspec`, `cargo test`, `pytest`, `go test` included), a compiler or bundler, a container build, and anything that starts a browser, an app server, a database, an emulator or parallel workers. A project or a brief that says some tests may run in your session means unit tests that start none of these; system, browser and integration tests always go through Takt. If you are unsure, it is heavy.

Takt's pre-tool hook enforces this: a heavy command you run directly is moved into a Takt job automatically (the line becomes `takt run ... -- <your command>`, the rest of it unchanged, and its first output line says so), and a `git commit` or `git push` whose repository hook runs a test suite becomes those checks as a Takt job, then the commit or push with the hook skipped. Run `takt run` yourself when you want control: a name, a size, `--detach`. Where the hook can't rewrite a line (inside `bash -c`, over ssh, a sleep loop), it refuses it and tells you the `takt run` line to use: run that. A project lists what may stay in the session in `takt.yml` under `local:`. When Takt says your session is at its memory cap, everything you run is slowed down: move the processes it names to `takt run` and stop them by their exact pid.

Leave out `--mem` and `--cores`: Takt sizes jobs from history, and every result says what the job used next to what it asked. Give a size only when a job was killed at its cap.

When the project has a `takt.yml` with `jobs:`, run them by name: `takt run test` (MCP `run` with `job: "test"`) runs that job's command with its needs, size, env and secrets; flags you add win. Use them before retyping their commands. `takt run -- <command>` still runs anything, and a word `takt.yml` doesn't name is a command as always.

## Where it runs

**Never pick a machine.** Takt places every job wherever there's room, by what it needs. Leave `--feature` out by default; every machine then helps. `takt run --machine <name>` exists only to test one machine when the user asks for that. Never ssh into a machine of the fleet to build, test or run containers: ask for what it has instead (`--feature darwin`, `cuda`, `nvenc`).

- **Linux jobs run in the project's own container.** Takt finds the image itself: a `.devcontainer/`, else a root `Dockerfile`. It builds the image once and the other machines pull it; it rebuilds when the Dockerfile or a lockfile changes. Sidecars (Postgres, Redis) come from the devcontainer's compose file and count toward the job's memory. Package and build caches (cargo, Gradle, npm, ccache, Go) and the image's own VOLUMEs persist per project.
- **Describe needs, not machines:** `--feature darwin` for macOS (a fresh macOS VM per job), `--feature xcode` or `ios-simulator` when it needs Xcode, `--feature windows` for Windows (a Windows machine of the fleet, or a fresh Windows 11 VM per job; the command goes to `cmd.exe` as it is, so quote one with `&&` as a single string; for Windows jobs, declare what they need in takt.yml `windows.setup`, a PowerShell script such as `winget install ...`, and `windows.env`: such a project's jobs run only in VMs from its own image, built on its first job, and `--feature windows-native` runs one on a Windows machine as it is instead), for a GPU the capability the job uses: `--feature cuda`, `nvenc`, `vaapi`, `vulkan`, `opengl`, `rocm` or `metal` (macOS VM jobs), never plain `gpu` (it means `cuda`), plus `--gpu-mem 8000` for its memory, `arm64`/`amd64` for an architecture, `browser` for a headless Chromium (in a container job it comes from the project's image: install it in the `.devcontainer/`, never in a production Dockerfile). Takt refuses a machine name.
- **`--here` only for this machine's running services or devices:** a job that talks to the dev server you started, the local development database, a browser against the app running here, or a device plugged in. It runs in your checkout as it is, on this machine only, while the others idle, so never use it for tests or builds, or because the code is here (Takt ships the code).
- A request bigger than any fitting machine runs with the most that machine can give, and the result says so.
- A wait reason like "waits for mac to run jobs again" means a person turned Run jobs here off on that machine (its state says "jobs off"): wait, or tell them; never `takt machine set <machine> --jobs on` it yourself unless asked. When someone turns a machine's jobs off, the jobs running there go back to the queue and run elsewhere under the same id: keep waiting on it.
- A machine marked Interactive has someone using it: Takt keeps 2 cores and 4 GB free there and runs jobs at the lowest priority, so jobs there can be slower and a wait can say "kept for interactive use". Never turn it off (`takt machine set <m> --interactive off`) yourself unless asked.
- **Adding a machine** (only when the person asks): `takt join <host>` from a machine in the fleet installs Takt there over the person's own SSH and joins it in one step; a host outside the network (a VPS) needs `--host <address it reaches>`, such as the coordinator's tailnet name, or `--tunnel` (a reverse SSH tunnel the coordinator keeps open). Without SSH, `takt join-command` prints a line to run there.
- **Special needs: check `takt capabilities` (MCP `capabilities`) first.** For each feature it lists the machines that run it now, the ones that could after a change (with the command), and why none can. A job no machine can ever run is refused at submit with that reason.
  - **Unavailable** (e.g. "cuda: no machine has an NVIDIA GPU"): tell the user plainly that the fleet can't run it and why; don't submit it or look for workarounds.
  - **Possible through a setting** (Windows VMs, macOS VMs, the Linux VM for containers on a Mac or Windows; the route names `setting`): turn it on with MCP `machine_setting`, or without MCP tell the user the command (`takt machine set <m> --windows on`). The machine then gets ready by itself (a Windows image takes about an hour) and the job waits for it. Turn a setting off only when the user asks (Windows off deletes that machine's Windows image).
  - **Possible, ask the user** (`ask_user`: a machine with jobs off, offline, waiting for login, or needing setup): only they can change it. Ask, e.g. "laptop could run this but has jobs off; can you turn them on?" (`takt machine set laptop --jobs on`, or the dashboard's ⋯ menu → Run jobs here). Never use a machine again yourself.

When the project has no image, its jobs run `--here`, on this machine only, and `takt run` says so: create a `.devcontainer/` as above rather than install things on machines. When detection is ambiguous, `takt.yml` takes one line: `image: ci/Dockerfile` or `image: ruby:3.4`.

## Code in, results out

Each job runs a clean snapshot of your checkout, uncommitted changes and untracked files included (gitignored files stay behind). Bring files back with `--artifact 'out/*.mp4'`; a failed browser test's screenshots come back by themselves. To build against another local repository that isn't pushed (a library patched in by a relative path, like a Cargo `[patch]` with `path = "../lib"`), add `--with ../lib`: it ships with its uncommitted changes and sits beside the checkout in the job as it does here. A job's edits to the code stay in its box: to change code, edit it in your checkout. To run one job after another, `takt wait` for the first, then submit the next.

## Secrets and environment

Secrets go in `takt.yml`'s `secrets:` (`RAILS_MASTER_KEY: { from_file: config/master.key }`, or `API_KEY: $(pass show api/key)`, any command that prints it): read when you submit, sealed to the worker, never on disk or in logs. Never write a secret's value into it. Plain values go on `--env NAME=VALUE`. Every job gets `TAKT_JOB_ID`, `TAKT_CORES` and `TAKT_MEM_MB`; size test parallelism from them.

## Never poll

`takt run` and `takt wait <id>` block until the job ends; `takt run` first prints `takt: job <id> ...`, and `takt run --detach` prints the id at once. MCP `run` answers inline when the job ends within 10 seconds, else returns its `job_id`: call MCP `wait` with it. A job that may outlast your shell tool's timeout: start it with `takt run --detach ...`, then run `takt wait <id>` as a background command, such as Claude Code's `run_in_background`, and you are told when it ends. After you start a job, wait for it only with `takt wait <id>` (or `takt logs <id> --until '<regex>'`): never by reading your harness's output file, searching `takt status` or `takt logs`, `sleep`, or a loop. If you lost the id, `takt status` lists your own jobs first. To wait for a ready line in a running job (a dev server's), use `takt logs <id> --until '<regex>'` (MCP: `logs` with `until`), never a sleep loop: it returns as soon as a line matches, and fails if the job ends first. If Takt says it is restarting, updating or unreachable, wait for it or tell the user; never run the work in your session instead.

## When you brief a subagent

When you start a subagent that may build, test, browse or render, paste this into its brief as it is, with no sizes and no exceptions:

> Every test run (one file included), build, browser, server, container build and render goes through Takt: `takt run --name "<project>: <what>" -- <command>`. Load the takt skill. Don't pass --here, --machine, --mem or --cores unless the skill says to. Never run them in your shell or over ssh. Wait for a job with `takt wait <id>` (`takt run` prints the id first), never by reading the harness's output file, searching `takt status`, or a sleep loop.
