# Takt: design

Takt is GitHub CI for your own machines, built for coding agents. Agents hand it builds and tests; it runs each one in an isolated image on whichever machine fits, and tells the agent when it is done.

Name and domain: Takt, takt.now (2026-11-27). A takt is the pace a production line runs at.

This file is the short version. [`docs/v2.md`](docs/v2.md) is the full record: what v2 changed, what it removed, and why.

## Why it exists

On 2026-11-27, baseline measurements of Chat with Work's landing queue over 9 days (467 entries, 370 CI runs, 101.4 machine-hours) showed 51.4% of all machine-hours were wasted (27.3% real failures sinking batches, 12.7% flaky failures, 11.5% infrastructure failures such as browser timeouts on slow laptops and SSH drops). Median queued-to-landed was 20m21s, and the slowest tenth was 1h11m41s. Almost none of the delay was a lack of hardware. It was wrong placement, no priorities, admission by load average, no cross-machine cancellation, duplicate runs, and heavy tests running inside agent sessions.

## The goal

The time from an agent asking to the agent knowing is as short as the machines allow. Two goals pull against each other on purpose:

- **Every machine as busy as possible.** Idle cores while work waits is a scheduler bug.
- **No cycle spent on work that can't help.** Work known to fail, already superseded, or already running elsewhere is waste.

`takt status` measures it: submit-to-result p50 and p90, queue wait, per-machine use, and wasted machine-hours by cause.

## Principles

1. **Needs, never machines.** A job says what it needs (`darwin`, `gpu`, `arm64`, memory, cores). Naming a machine is refused. `--here` is the one way to say "this machine", for its running services and attached devices.
2. **Isolated by default.** Every job runs in the project's own container image, or a fresh macOS VM. Nothing is installed on a machine's host.
3. **Reserve, and check real memory.** Admission counts reserved cores, memory and GPU memory, plus a live `MemAvailable` and Linux PSI floor.
4. **Spread.** Place on the fitting machine with the most room left. Wake a sleeping machine rather than overcommit an awake one.
5. **Learn from history.** Size jobs that name no size from their own past peak memory and cores. Clamp a request no machine can give, and say so.
6. **Nothing dies silently.** Every job ends `done`, `failed`, `cancelled` or `lost`, with a reason. When the agent that ran a job goes away, the job is cancelled.
7. **Infrastructure failures are the scheduler's problem.** A lost machine or a known crash pattern retries once on another machine, never blamed on the commit.
8. **Stop waste early.** Fail-fast groups and supersede keys cancel doomed or stale jobs across machines. Identical jobs in flight are joined.
9. **Tell, don't be asked.** `takt run` and `takt wait` block until the job ends; MCP `submit` answers inline within 10 seconds.
10. **Queues, never vetoes.** The skill and MCP tool descriptions tell agents: a busy fleet means wait, never skip verification.
11. **Few concepts.** Job, machine, image, secret, cache. Everything else is a property of one of them.

## Shape

- **Coordinator.** One process on one machine, with one SQLite database. The CLI and MCP reach it over a Unix socket on its machine and over TLS on port 7743 with the worker's token elsewhere; workers over TLS on port 7743; the dashboard is on `127.0.0.1:7742`.
- **Workers.** Every machine runs `takt worker`, which dials out to the coordinator, pinned to its key, and keeps one connection open. A machine joins by running the line `takt join-command` prints. No SSH, no ports open on workers.
- **Code.** `takt run` snapshots the working tree, uncommitted changes included, as a commit on the coordinator. The worker gets it over its connection.
- **Images.** From `takt.yml`'s `image`, else `.devcontainer/`, else a root `Dockerfile`. One machine builds an image and pushes it to the coordinator's built-in registry; others of the same architecture pull it.
- **macOS.** A Mac runs Tart and the worker only. Each macOS job runs in a fresh VM; Linux container jobs run in one Linux VM that starts on demand.
- **Windows.** A Windows machine runs Windows jobs natively, and with its Linux VM setting on, Linux container jobs in a WSL 2 distro of Takt's own that starts on demand and stops when idle.
- **Secrets.** Resolved by the submitter, sealed to the worker that runs the job, masked in its log, never stored in the clear.
- **Power.** Takt can put idle machines to sleep and wake them with Wake-on-LAN when queued work needs them.
- **Config.** None needed. An optional `takt.yml` names jobs (`takt run test`), the image, `prepare` and secrets.

## Not built yet

Windows-native jobs in VMs on Linux KVM hosts, Tart images in the registry, highly available coordinators, and multi-user permissions.
