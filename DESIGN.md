# Takt: design, version 1

Takt is the software factory floor for your agents. Agents hand it work, it runs that work on the right machine at the right time, and it tells them when it is done. Every machine is a station, every agent is on the line, and the line stops when something breaks.

Name and domain: Takt, takt.now (Carmine, 2026-11-27). A takt is the pace a production line runs at.

## What SSH and an agent can't do alone

An agent with SSH can run a command on another box. Ten agents with SSH cannot coordinate across five machines without tripping over each other. Takt adds the eight things that require one shared brain:

1. **One view of reserved and real capacity.** Reservations stop two agents from piling onto the same idle machine, while a live `MemAvailable` and Linux PSI floor keeps non-Takt processes (desktop, Postgres, agents) from getting OOM-killed.
2. **Priorities and preemption across machines.** Shipping work (`ship`) beats agent checks (`check`), which beat exploration (`explore`) and background work (`idle`). When a high-priority job cannot fit, Takt nominates a machine, freezes or evicts the lower-class job with the least work invested, and holds the freed slot atomically.
3. **Learned durations and the fastest machine per job kind.** Takt records wall time, peak memory, and outcome per `(job_kind, machine)`. Placement prefers the fastest healthy machine for that kind; supervision knows when a job is hung; backfill uses the p80 duration instead of a guess.
4. **Group fail-fast and superseding across machines.** Jobs share a `group_id` (for split suites like `rest` + `system`) or a `supersede_key` (branch + check). The moment one half fails or a newer commit arrives, sibling and stale runs on every machine are cancelled.
5. **In-flight deduplication and short-TTL pass caching.** Identical jobs (`command + commit + environment`) attach to the running job instead of running twice, and recent clean passes return immediately unless `--no-cache` is set.
6. **Infrastructure retries elsewhere.** A lost SSH connection, crashed browser (`invalid session id`), OOM kill, or timeout pattern is retried once on another machine, never blamed on the commit. Consecutive infrastructure failures put a machine into a short cooldown.
7. **Warm environments prepared in idle time.** When a machine has spare capacity, Takt prepares project environments and fetches recent git commits ahead of the next job.
8. **Results pushed to the agent that asked.** Agents do not poll. Short commands return inline; longer jobs push state transitions via MCP notifications or unblock `takt wait`.

## Why it exists

On 2026-11-27, baseline measurements of Chat with Work's landing queue over 9 days (467 entries, 370 CI runs, 101.4 machine-hours) showed 51.4% of all machine-hours were wasted (27.3% real failures sinking batches, 12.7% flaky failures, 11.5% infrastructure failures such as browser timeouts on slow laptops and SSH drops). Median queued-to-landed was 20m21s, and the slowest tenth was 1h11m41s. Almost none of the delay was a lack of hardware. It was wrong placement, no priorities, admission by load average, no cross-machine cancellation, hung jobs, duplicate runs, and heavy tests running inside agent sessions.

## The goal

The fastest agent-native work scheduler there is, proven and felt: the time from an agent asking to the agent knowing is as short as the machines allow. Two goals pull against each other on purpose:

- **Every machine as busy as possible.** Idle cores while work waits is a scheduler bug.
- **No cycle spent on work that can't help.** Work known to fail, already superseded, already done, or running where it will time out is waste, and waste is worse than idle.

Measured continuously in `takt status`: submit-to-result (median and p90), queue wait, per-machine utilization, and wasted machine-hours by cause (superseded, cancelled by fail-fast, duplicate avoided, infrastructure failure).

## Principles

1. **Place by fit, never degrade silently.** A job runs where its needs and the machine's own constraints are met, or it waits. A slow machine is never a silent fallback for browser tests.
   A request no eligible machine can ever give (more memory than its size, or than it has free after 2 minutes counting Takt's own jobs as memory that comes back; more than twice its cores) is clamped to the most the best of them can give, reservation and memory cap both, and `takt status`, the job's log and the coordinator's log say so. It never waits forever.
2. **Reserve, and check real memory.** Admission checks declared (or learned peak) cores, RAM, and GPU against active reservations, plus a live `MemAvailable` and Linux PSI (`memory.pressure`) safety floor.
3. **Priority classes with aging, nomination, and cheap preemption.** Four classes (`ship`, `check`, `explore`, `idle`) with aging within each class. Preemption picks the victim with the least work invested, nominates the machine atomically so nothing steals the slot, and on Linux uses `cgroup.freeze` + `memory.reclaim` before resorting to kill-and-requeue.
4. **Learn from history.** Record duration, peak RAM, and pass/infra-fail rates per `(job_kind, machine)`. Use p80 durations for backfill windows and 2x expected duration for hung-job warnings.
5. **Nothing dies silently.** Every job ends in `done`, `failed`, `cancelled`, or `lost` (with reason). When an owner disconnects, its non-detached jobs are cancelled.
6. **Tell, don't be asked.** Push events via MCP or unblock `takt wait`; return short jobs (< 10s) inline so agents skip an extra turn.
7. **Infrastructure failures are the scheduler's problem.** Signal exits, OOM kills, lost machines, SSH drops, and configured crash patterns retry once on a different machine. Two consecutive infra failures put a machine in cooldown until a health probe passes.
8. **Don't run the same thing twice.** Identical in-flight jobs merge; recent passing results return from cache (short TTL, `--no-cache` opt-out). Failed runs are never silently served from cache.
9. **Fill every gap safely.** Backfill smaller jobs around a reserved head-of-line job only when their p80 duration fits before the reservation starts; use idle time to warm environments and run `idle` work.
10. **Stop waste early.** First-class `group_id` (with `fail_fast`) and `supersede_key` cancel doomed or stale jobs across all machines immediately.
11. **Queues, never vetoes.** The installed skill and MCP tool descriptions tell agents explicitly: Takt queues work, it never vetoes it. A busy machine means wait, never skip verification.
12. **Few concepts.** Four concepts below. Everything else is a property of one of them.

## Four concepts

### Machine: everything it has and allows

A machine is any host the coordinator reaches over SSH with Takt's own key (`~/.ssh/takt_ed25519`), or `local` on the coordinator itself. Probing discovers:

- OS, arch, CPU cores, total and live `MemAvailable` RAM, Linux PSI `memory.pressure`, GPUs (vendor, model, VRAM), free disk;
- **features**: named one-line probes exiting 0 when present (`kvm`, `xcode`, `ios-simulator`, `docker`, `cuda`, `nvenc`, plus project-defined probes);
- **constraints** (machine-side policy): optional rules declared by the host (for example `deny_features: [browser]`, `max_cores: 16`, or `min_priority: ship` on battery);
- **speed and health**: measured per-job-kind durations (p50, p80), peak RAM, last success timestamp (tie-breaker), and consecutive infra-failure cooldown state.

### Environment: everything a job needs set up

An environment is the project's own container image (Carmine, 2026-11-29: most projects already have a Dockerfile, so use it instead of reinventing setup). Takt finds it from `takt.toml`'s one `image` or `dockerfile` line, a devcontainer (with compose sidecars), or a root Dockerfile, builds it once per machine keyed by a hash of the Dockerfile, its lockfiles and COPY sources, and reuses it; compose sidecars count toward the job's reservation (their declared limits when all set one, else their measured peak plus 25%, else 1 GB each until measured), and a sidecar without a limit of its own is capped at that allowance; VOLUMEs the image declares persist in named per-project volumes; per-project volumes keep package and build caches warm. Jobs that need macOS, Xcode, Windows or one machine's services run on the host, where `requires` and `[prepare]` still apply. Code reaches a worker as a git commit fetched over SSH into a clean worker worktree (uncommitted changes can be shipped as a temporary bundle).

### Job: a command, needs, environment, priority, and lifecycle

- `command`, working directory or git commit, optional `kind` (for history lookup; defaults to normalized command);
- `needs`: `cores`, `mem_mb`, `gpu_mem_mb`, required `features`, optional `exclusive` flag;
- `environment`: optional environment name;
- `priority`: `ship` (3), `check` (2), `explore` (1), `idle` (0);
- `group_id` (with `fail_fast: bool`) and `supersede_key` (cancels older queued/running jobs with the same key);
- `key` (default: `command + commit + env_hash`) and `no_cache` flag;
- `owner`, `timeout`, `preemptible` (default true below `ship`), `infra_patterns`.

### Queue: the scheduler

One SQLite-backed queue on the coordinator. Every scheduling tick runs pure placement logic over the current snapshot:

1. **Filter:** keep online, non-cooled-down machines whose features, free reserved resources, live `MemAvailable`/PSI floor, and machine-side constraints satisfy the job.
2. **Score:** rank feasible machines by measured p50 speed for `job.kind` (fastest first), environment warmth, most recent successful run (health tie-breaker), and least allocated spread.
3. **Reserve & dispatch:** record the reservation atomically in SQLite before launching over SSH (late binding: jobs are never pre-assigned to per-machine queues).
4. **Nominate & preempt:** if a `ship` (or aged `check`) job has no feasible machine, pick the machine where preempting lower-class preemptible jobs loses the least elapsed work, nominate that machine for the job, freeze (`cgroup.freeze` + `memory.reclaim` on Linux) or evict the victims, and start the job as soon as capacity clears.
5. **Backfill:** while the head-of-line job waits on a nominated machine, run smaller waiting jobs whose p80 duration fits before the blocking jobs finish.

## Native resource enforcement

- **Linux:** each job runs in a systemd user scope (`systemd-run --user --scope --slice=takt-jobs.slice`) with `MemoryMax` and `CPUWeight`. Pausing uses `cgroup.freeze` plus `memory.reclaim` to push pages to swap instead of killing work; peak RAM is read from `memory.peak`. GPUs are accounted by VRAM and pinned with `CUDA_VISIBLE_DEVICES`.
- **macOS:** worker tracks the job's process tree RSS, stops it if it exceeds its reservation by a safety margin, and lowers lower-class jobs with `taskpolicy`. Pausing uses `SIGSTOP` / `SIGCONT` (or stop-and-requeue under memory pressure).
- **Windows (later):** Job Objects with memory and CPU limits.
- **Stopping a job takes everything it started.** On Linux each unit of the attempt (job, mise, and prepare scopes, runner service) is stopped on its own, then `cgroup.kill` clears any cgroup still holding processes, so daemons that left the process group (`pg_ctl start`) go too. On macOS the runner's watcher records every process of the job's tree in `tracked.pids`, kept after a daemon reparents to launchd, and stop kills the runner, its descendants, and every tracked process that still has the same start time.
- **Reaper.** Every minute the coordinator sends each online worker the attempts it still considers running there (every non-terminal job, including what reattach adopted), and `takt worker reap` stops any other attempt with live processes that started over 2 minutes ago, plus Takt-labelled containers. That catches a cancel whose stop never arrived, an attempt left behind by a failover, and daemons a finished job left in its scope. Ids the coordinator did not issue (`takt run` fallbacks) are never touched.

## Transport: SSH only

- Dedicated key `~/.ssh/takt_ed25519` installed by `takt add` into each host's `~/.ssh/authorized_keys` (never through an interactive password manager agent).
- Multiplexed, kept-warm SSH connections via `golang.org/x/crypto/ssh`.
- **Offline means unreachable.** A machine misses a heartbeat only when no SSH session opens (dial, handshake, keepalive, or session failure) or the probe errors. A probe that outlives its 15 s deadline while the host still answers keepalives is a busy machine: it keeps its last numbers and stays online. Workers cache their feature, tool, and package manager detection in `~/.cache/takt/probe-static.json` (refreshed in the background after 5 minutes), so a probe only measures live numbers (about 0.1 s on the Mac mini).
- No worker daemons, no open ports, no TLS/mTLS PKI. `takt add` copies the single static `takt` binary for the target OS/arch to `~/.local/bin/takt` on the worker and runs `takt worker probe`.

## Install story (end to end)

```bash
curl -fsSL https://takt.now/install | sh
```

1. Detects OS (`linux`, `darwin`; Windows planned later) and arch (`amd64`, `arm64`), downloads the matching static `takt` binary (from release URL or local `--from-dir` during development) to `~/.local/bin/takt`.
2. Runs `takt init`:
   - Generates `~/.ssh/takt_ed25519` if missing.
   - Installs and starts the coordinator user service (`systemd --user` on Linux, `launchd` on macOS) listening on `~/.local/state/takt/coord.sock`.
   - Registers the local machine (`local`).
   - Detects installed coding agents (Claude Code, Codex, Antigravity/Gemini, Cursor) and offers to add the `takt` MCP server and install the short Takt skill into each.
   - Reads reachable hosts from `~/.ssh/config`, offers each with a yes/no prompt, and runs `takt add <host>` (installs the public key if needed, copies the matching static `takt` binary for the remote OS/arch, probes features/resources, and prints what it found).

## Interfaces

### MCP tools (official Go MCP SDK)

Every tool description reminds the agent: *Takt queues heavy work across your machines; it never vetoes a task. Submit work and wait for the result rather than skipping checks.*

- `submit`: Queue a job (`command`, `cwd`, `kind`, `cores`, `mem_mb`, `gpu_mem_mb`, `features`, `priority`, `group_id`, `fail_fast`, `supersede_key`, `no_cache`, `timeout`). If the job finishes within 10 seconds, returns the final result inline; otherwise returns `job_id`, `state`, and `queue_position`.
- `status`: Return coordinator summary: machines (online/cooldown, reserved vs real free RAM, running jobs), queued jobs with wait reasons, recent p50/p90 submit-to-result times, and wasted machine-hours by cause.
- `wait`: Block until `job_id` (or all jobs in `group_id`) reaches a terminal state; returns exit code, machine, duration, peak RAM, and log tail.
- `logs`: Return the last N lines (or full stream) of a job's output.
- `cancel`: Cancel a queued or running job (or an entire `group_id`).
- `machines`: List machines, their probed features, machine-side constraints, health, and learned per-kind speeds.

### CLI

- `takt init` (set up service, key, agent MCP/skill, and offer SSH hosts)
- `takt serve` (run the coordinator daemon)
- `takt add <ssh-host> [--name NAME] [--deny-feature F] [--max-cores N]`
- `takt machines`
- `takt run [--priority check] [--cores N] [--mem 4G] [--feature F] [--group G] [--supersede K] [--kind K] [--no-cache] -- <command>`
- `takt submit ...` (same flags, returns job ID immediately)
- `takt wait <id>`
- `takt logs <id> [-n 100]`
- `takt cancel <id>`
- `takt status [--json]`
- `takt mcp` (stdio MCP server talking to the coordinator socket)
- `takt worker <probe|exec|prepare>` (invoked over SSH by the coordinator)

## On-disk layout

- `~/.local/bin/takt` (single static binary, same binary on coordinator and workers)
- `~/.ssh/takt_ed25519` and `~/.ssh/takt_ed25519.pub` (dedicated SSH key)
- `~/.config/takt/config.json` (optional project/machine constraints, infra failure patterns, environments)
- `~/.local/state/takt/takt.db` (single SQLite WAL database: machines, jobs, history, events)
- `~/.local/state/takt/coord.sock` (local Unix socket for CLI and MCP)
- `~/.local/state/takt/logs/<job-id>.log` (job output logs, pruned after 7 days)
- `~/.cache/takt/worktrees/` and `~/.cache/takt/envs/` (on workers)

## How you read it in an afternoon

Target total: ~2,200 lines of Go across 8 small packages (excluding tests).

| Package | Responsibility | Target size |
| :--- | :--- | ---: |
| `internal/model` | Four concepts (`Machine`, `Environment`, `Job`, `Queue` snapshot) and enums | ~180 LOC |
| `internal/store` | Pure-Go SQLite schema, CRUD, history stats (p50/p80/peak RAM), pass cache | ~350 LOC |
| `internal/sched` | Pure-function scheduler: filter, score, nominate/preempt, p80 backfill, fail-fast, dedupe | ~400 LOC |
| `internal/worker` | Local/remote probe, Linux systemd/cgroup v2 + macOS exec/freeze/reclaim | ~320 LOC |
| `internal/ssh` | Dedicated-key SSH client pool, binary copy, remote exec, git commit sync | ~280 LOC |
| `internal/coord` | Coordinator loop, Unix socket JSON API, supervision, infra retry, SSE push | ~420 LOC |
| `internal/mcp` | Official Go MCP SDK server bridging tools + notifications to `coord` | ~220 LOC |
| `internal/install` | `takt init`, systemd/launchd unit writers, agent MCP/skill config, SSH host discovery | ~250 LOC |
| `cmd/takt` | CLI flag parsing and dispatch | ~220 LOC |

## Not in version 1

Web dashboard, multi-coordinator HA, multi-user auth/permissions, Windows workers, automatic test-file splitting across machines, merge-queue speculation trees, and flaky-test quarantine. The landing queue becomes a client of Takt at `ship` priority once v1 proves itself.
