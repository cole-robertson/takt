---
layout: default
title: Design
nav_order: 6
description: Takt's five concepts, how a job runs, how the scheduler places it, the registry, and the map of the code.
---

# Design

Takt is the job scheduler for your coding agents. A job is a command that runs in an isolated image on whichever machine fits it best. Workers dial in to one coordinator, get the job, run it, stream the log back and throw the box away. The coordinator keeps its state in one SQLite database.

## Five concepts

- **Job**: a command, its image, the resources it needs (cores, memory, GPU memory), what it runs on (`darwin`, `cuda`, `vaapi`, `arm64`...), its secrets, priority and timeout.
- **Machine**: a worker, with its labels and capacity.
- **Image**: a container image for Linux jobs, or a Tart VM image for macOS jobs.
- **Secret**: an environment variable the submitter resolves, sealed to the worker that runs the job, masked in its log.
- **Cache**: a named per-project volume (package and build caches, and the VOLUMEs an image declares) kept on each machine.

## How a job runs

1. `takt run` snapshots the working tree as a commit, uncommitted changes included, and pushes it to the coordinator's git store.
2. Takt picks the image: `takt.yml`'s `image`, else `.devcontainer/`, else a root `Dockerfile`. macOS jobs use a Tart VM image.
3. The scheduler places the job and sends it over the chosen worker's open connection.
4. The worker gets the commit from the coordinator and starts the container (or VM) with the job's caches, sidecars, secrets and memory cap. It streams the log and reports the exit code, peak memory and CPU.
5. Artifacts the job declared come back to the working directory. The box is removed.

A Mac runs container jobs in one Linux VM that starts on demand; a Windows machine, with its Linux VM setting on, in a WSL 2 distro of Takt's own that starts on demand and stops when idle. Windows jobs run natively on a Windows machine, or in a fresh Windows VM.

Jobs run as a non-root user: the devcontainer's `remoteUser`, else the image's `USER`, else the submitter's uid mapped into the container.

`--here` is the one way out of isolation. It runs on the submitting machine, in the checkout as it is, in one systemd scope capped at the job's memory (where there is no systemd user session, a Mac or a container, as a plain process group with no cap). It is for that machine's running services and attached devices only.

## Scheduling

1. **Filter.** Keep machines that are online, have the labels the job needs, and have the cores, memory and GPU memory free, counting reservations. A live floor on `MemAvailable` and Linux PSI keeps processes outside Takt safe.
2. **Spread.** Pick the fitting machine with the most free capacity left after placing the job. A machine that runs the job natively comes before one that would run it in a VM (a Linux machine's own Docker before a Mac's Linux VM or a Windows machine's WSL2, a Windows machine before a Windows VM), unless only the VM host fits without overcommitting; a job never waits for a native machine, and when it runs in a VM anyway its log says why. Ties go to a machine that isn't the coordinator's, then to one that already has the project's newest image.
3. **Wake instead of overcommit.** A machine may reserve up to twice its cores while its real CPU use stays under 85%. When the only fitting awake machine would have to overcommit, and an asleep auto-sleep machine takes the job outright, Takt wakes that machine and the job waits for it. If it isn't back within 3 minutes, the job overcommits after all.
4. **Queue order.** Priority (`P0` to `P3`), then age. A `P2` or `P3` job that has waited 30 minutes queues one class higher. A job that can't be placed doesn't hold up later ones that can.

Around that:

- **Sizing.** A job that names no size is sized from its own history of peak memory and cores. A request no machine can ever give is clamped to the most the biggest fitting machine can give, and the job says so.
- **Retries.** A job killed at its memory cap is retried once with more. So is a job stuck at its cap with nothing killed: when its cgroup keeps reaching the cap (memory.events `max` climbing) and its own memory pressure stays above 20% for 2 minutes, its log says so ("this job is stuck at its 2G memory cap (it asked for no --mem, so it got the 2 GB default) ... ask --mem 3G"), and Takt stops it and treats it as a cap hit. A job lost to the infrastructure (its machine dropped, its process killed by a signal) is retried once on another machine. A job whose machine's link fails as it is being started (its worker restarting to update) never started, so that costs it nothing: it goes back to the queue under its own id and in its place, says it "waits for workstation to reconnect", and starts once the machine is back, or elsewhere if another machine can take it first. Only after 3 such trips within 3 minutes is it lost.
- **Waste.** A failure in a group cancels its siblings on every machine. A newer job with the same supersede key cancels the older one. An identical job already in flight is joined: the same snapshot of the working tree (uncommitted and untracked files included), command, subdirectory, environment and artifact patterns. The joined job says so, naming the job and the checkout it came from, gets that run's result, and gets its artifacts written into its own checkout by its own client. If the job it joined is cancelled, it runs on its own. `--no-cache` runs a job afresh.
- **Ownership.** When the agent that ran `takt run` goes away, its job is cancelled. `takt run --detach` jobs keep running on their own.

## Workers and transport

Takt doesn't use SSH. `takt join-command` prints a line that installs `takt` from the coordinator and joins the machine with a token. The worker then dials the coordinator over TLS, pinned to the coordinator's key, and keeps one connection open for jobs, code, logs, telemetry and images. Workers open no ports. See [Machines](/machines/).

## Registry

The coordinator serves a container registry on the workers' TLS port. The first machine that needs an image builds it and pushes it as `takt/<project>:<hash>-<arch>`, where the hash covers the Dockerfile, its lockfiles and the files it copies. Other machines of the same architecture pull it. Workers reach the registry through a local proxy over their own connection, so Docker needs no registry setup.

If the registry doesn't answer or a pull fails, the worker builds the image itself. Pushing never holds up the job. The registry keeps the newest 3 tags per project and architecture (only the newest when its disk is short), every tag a queued or running job needs (`takt run` works out the hash when it submits), and every tag pushed in the last 30 minutes, so a push racing the submit of a job that needs it stays.

## Secrets

The submitter resolves each secret, seals the values with the public key of the worker the job lands on (a NaCl sealed box), and only that worker opens them. The coordinator stores sealed blobs only, and keeps them across a restart until the job ends. Values are masked in the job's log and never reach the database, status or MCP output. See [Code shipping and secrets](/code-and-secrets/).

## Reading the code

| Package | What it does |
| :--- | :--- |
| `cmd/takt` | CLI flags and dispatch |
| `internal/coord` | Coordinator: the client API (Unix socket, and HTTPS for other machines), the worker links, placement loop, retries, the installer, sleep and wake, the dashboard |
| `internal/sched` | Pure-function scheduler: filter, spread, wake, sizing, fail-fast, supersede, dedupe |
| `internal/store` | SQLite schema, jobs, machines, history, pruning |
| `internal/worker` | The worker service: probe, containers, Tart VMs, `--here` scopes, telemetry, readiness |
| `internal/link` | The worker connection: the coordinator calls commands the worker runs in its own process |
| `internal/registry` | The built-in image registry |
| `internal/container` | Finding a project's image and sidecars |
| `internal/gitship` | Working-tree snapshots and code transport |
| `internal/secrets` | Sealing and opening secrets |
| `internal/config` | `takt.yml` |
| `internal/power` | Wake-on-LAN and sleep |
| `internal/protect` | Protected agent sessions (`takt protect`, `takt agent`) |
| `internal/mcp` | The MCP server |
| `internal/install` | `takt setup`, services, the agent skill |
