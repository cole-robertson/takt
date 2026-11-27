---
layout: default
title: Why Not Just SSH?
nav_order: 2
description: Eight things a coding agent with SSH cannot do on its own across multiple machines.
---

# Why Not Just SSH?

By itself, a coding agent only runs commands on the machine its terminal sits on, thrashing RAM while other machines sit idle. Adding SSH lets an agent reach another host, and adding a local lock script stops OOM kills, but ten agents racing over SSH still lack one shared scheduler.

## Eight things SSH and an agent cannot do alone

1. **One view of reserved and real capacity.** Checking `uptime` over SSH is a race condition: two agents see load 0.2 and both launch 14 GB test suites. Takt reserves cores, RAM, and GPU memory atomically before launching, and checks live `MemAvailable` and Linux PSI (`memory.pressure`) so outside processes are never OOM-killed.
2. **Priorities and cheap preemption across machines.** With raw SSH, an exploratory test run blocks a production release. Takt enforces four priority classes (`ship`, `check`, `explore`, `idle`), nominates a machine atomically for waiting `ship` work, and on Linux freezes the lower-class job with the least work invested (`cgroup.freeze` + `memory.reclaim`).
3. **Learned durations and the fastest machine per job kind.** Takt records wall time and cgroup `memory.peak` per `(job_kind, machine)`. Placement prefers the fastest healthy host for that job kind, backfill uses p80 durations, and agents' bad memory guesses are overridden by real history.
4. **Group fail-fast and superseding across machines.** Split test runs share a `group_id` with `fail_fast: true`. When `rest` fails on `mac-mini` at minute 3, Takt cancels `system` on `workstation` immediately. When an agent pushes a new commit with the same `supersede_key`, the stale run stops right away.
5. **In-flight deduplication and short-TTL pass caching.** Two agents submitting the same check on the same commit attach to one run instead of running twice. Recent clean passes return in 0.0s unless `--no-cache` is passed.
6. **Infrastructure retries elsewhere.** A dropped SSH session, OOM kill, or crashed Chrome (`invalid session id`) retries automatically on a different machine and never gets blamed on the commit. Two consecutive infrastructure failures put a machine in cooldown.
7. **Native memory and CPU enforcement.** Every job runs in its own Linux systemd user scope (`MemoryMax`, `CPUWeight`) or macOS `taskpolicy` wrapper. A runaway test never kills your editor or agent session.
8. **Results pushed without polling.** Short commands (< 10s) return inline from the MCP `submit` tool; longer runs unblock `takt wait` or push completion so agents stop burning turns asking "done yet?".

## Before and after

### Before: raw SSH from two agents

```sh
# Agent 1 checks load, sees 1.2, starts a 14 GB browser suite on mac-mini
ssh mac-mini "cd ~/repo && bin/rails test:system"

# 3 seconds later, Agent 2 also sees load 1.2 and starts another suite on mac-mini
ssh mac-mini "cd ~/repo && bin/rails test"

# Both thrash RAM; browser tests time out; Agent 1 blames its commit and retries
```

### After: Takt

```sh
# Both halves enter one group with fail-fast and declared needs
takt submit --priority check --cores 8 --mem 8G --group pr-42 --fail-fast -- bin/rails test
takt submit --priority check --cores 8 --mem 8G --group pr-42 --fail-fast -- bin/rails test:system
```

Takt places each half on the fastest machine that has free reserved cores, enough live `MemAvailable`, and the required features. If one half fails, the other stops immediately. If another agent submits the same check on the same commit, it attaches to the running job.
