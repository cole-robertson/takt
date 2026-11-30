---
layout: default
title: Design
nav_order: 4
description: Four concepts, the pure-function scheduler, native OS limits, SSH-only transport, and the codebase map.
---

# Design

Takt is built around four concepts and a single SQLite-backed coordinator. The entire codebase is ~3,500 lines of Go, small enough to read in an afternoon.

## Four concepts

### 1. Machine

Any host reachable over SSH with `~/.ssh/takt_ed25519` (plus `local` on the coordinator). Probing discovers OS, architecture, CPU cores, total RAM, live `MemAvailable`, Linux PSI `memory.pressure`, GPUs, free disk, and named **features** (`kvm`, `docker`, `cuda`, `nvenc`, `xcode`, `ios-simulator`, `ruby`, `go`, `node`, `local`).

Machines can also declare **constraints** (HTCondor-style symmetric policy): `deny_features`, `max_cores`, and `min_priority`. A slow laptop with `--deny-features browser` will never be handed headless Chrome tests.

### 2. Environment

The project's own container image: from its devcontainer or root Dockerfile, built once per machine and keyed by a hash of the Dockerfile and its lockfiles, with compose sidecars and per-project cache volumes. Jobs that need macOS run in a fresh macOS VM, and jobs that need one machine's own services run `--here`, in one systemd scope.

### 3. Job

A command, working directory, `kind` (for speed and peak-RAM history), resource `needs` (`cores`, `mem_mb`, `gpu_mem_mb`, `features`, `exclusive`), `priority` (`ship`, `check`, `explore`, `idle`), optional `group_id` with `fail_fast`, optional `supersede_key`, and deduplication key.

### 4. Queue

One SQLite WAL database on the coordinator (`~/.local/state/takt/takt.db`). Every scheduling tick feeds an immutable snapshot into a pure-function scheduler (`internal/sched`) that returns explicit actions: `Start`, `Nominate`, `Preempt`, `Cancel`.

## Scheduler rules

1. **Filter:** keep online, non-cooled-down machines whose features, machine-side constraints, unreserved cores/RAM/GPU, live `MemAvailable` floor (requested RAM + 2 GB headroom), and Linux PSI (< 10%) satisfy the job's effective needs (the max of declared RAM and learned historical `memory.peak`).
2. **Score:** rank feasible machines by measured p50 duration for `(job.kind, machine)` (fastest first), environment warmth, Buildkite-style recency-of-success tie-breaker, and least-allocated spread.
3. **Reserve atomically:** reservations are updated in memory and SQLite before the SSH command starts. Jobs are never pre-assigned to per-machine queues (late binding).
4. **Nominate and preempt:** when a `ship` (or aged `check`) job has no feasible machine, pick the machine where preempting lower-class preemptible jobs loses the **least elapsed work** (newest victim first), nominate that machine atomically so nothing steals the slot, and pause victims (`cgroup.freeze` + `memory.reclaim` on Linux) or requeue them.
5. **Backfill with p80 windows:** while a head-of-line job waits on a nominated machine, smaller waiting jobs may run there only if their measured p80 duration fits before the nominated start time.
6. **Infrastructure retries and cooldown:** signal exits (137/143), SSH drops, timeouts, and crash patterns (`invalid session id`, `condition was not met`) retry once on a different machine. Two consecutive infrastructure failures put a machine into a 2-minute cooldown.

## Native resource enforcement

- **Linux:** `systemd-run --user --scope --slice=takt-jobs.slice` with `MemoryMax` and `CPUWeight`. Peak RAM is read from `memory.peak`. Preemption freezes via `cgroup.freeze` and pushes pages to swap with `memory.reclaim`.
- **macOS:** `taskpolicy -b` for lower-priority classes (`explore`, `idle`) and process-tree RSS tracking.
- **Transport:** `golang.org/x/crypto/ssh` with a dedicated key (`~/.ssh/takt_ed25519`), keepalives, and `.local` mDNS resolution with `CGO_ENABLED=0`. No worker daemons, no open ports, no TLS PKI.

## Reading the codebase in an afternoon

| Package | Responsibility |
| :--- | :--- |
| `internal/model` | Four concepts (`Machine`, `Environment`, `Job`, `StatusSummary`) and enums |
| `internal/store` | Pure-Go SQLite (`modernc.org/sqlite`) schema, CRUD, p50/p80/peak RAM history, pass cache |
| `internal/sched` | Pure-function scheduler: filter, score, nominate/preempt, p80 backfill, fail-fast, dedupe |
| `internal/worker` | Local/remote probe, Linux systemd/cgroup v2 and macOS exec/freeze/stop |
| `internal/ssh` | Dedicated-key SSH pool, mDNS fallback, binary deployment, remote exec |
| `internal/coord` | Coordinator loop, Unix socket JSON API, supervision, infra retries, push waiters |
| `internal/mcp` | Official Go MCP SDK server bridging tools to the coordinator socket |
| `internal/install` | `takt init` (SSH key, systemd/launchd service, agent skill, SSH host discovery) |
| `cmd/takt` | CLI flag parsing and dispatch |
