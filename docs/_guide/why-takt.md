---
layout: default
title: Why Takt Exists
nav_order: 1
description: The scheduling failure modes that hit any multi-agent, multi-machine setup, and how Takt resolves them.
---

# Why Takt Exists

Run one coding agent on one workstation and a shell is enough. Run ten coding agents across three to five machines (a desktop, a Mac mini, a couple of laptops, a spare Linux box) and throughput collapses. Work queues for an hour while cores sit idle elsewhere.

On one five-machine fleet running ten coding agents over nine days (370 CI runs, 101 machine-hours), **51% of all machine-hours went to runs that failed**: 27% real failures sinking batches, 13% flaky tests, and 11% infrastructure timeouts and connection drops. Median submit-to-land time was 20 minutes; the slowest tenth took over an hour. Almost none of that delay was a shortage of hardware.

## Eight failure modes

1. **Poor placement.** Sending timing-sensitive work (headless browser suites, integration tests) to a slow laptop causes assertion timeouts on clean commits. A machine that cannot run a job class reliably should never be a silent fallback for it.
2. **Priority inversion.** Without strict classes, an agent's exploratory test run or benchmark starves a release or landing-queue build waiting for the fastest host.
3. **Oversubscription and OOM kills.** Admitting jobs by 1-minute load average races against reality: two agents see load `0.4` on an idle host and both launch 14 GB test suites, triggering the kernel OOM killer and taking down an agent session or desktop.
4. **Head-of-line blocking.** A large or stalled job holds a machine while smaller, fast checks queue behind it with no backfill window.
5. **Wasted work.** Superseded runs from an older commit, duplicate runs of the exact same check, and sibling halves still burning cores on another machine after the first half already failed.
6. **Infrastructure faults masquerading as regressions.** A crashed browser (`invalid session id`), a dropped SSH connection, or an OOM kill exits non-zero and looks like broken code, rejecting a clean change and forcing bisection.
7. **Lost and orphaned jobs.** A hung test holds a slot overnight, or a build keeps running long after the agent session that submitted it ended.
8. **Polling.** Agents burn turns and context asking "done yet?" instead of waiting on a push event or getting short checks back inline.

## What Takt does about each

- **Admission by reservation, plus a real memory floor.** Takt accounts for reserved cores, RAM, and GPU memory before launch, checks live `MemAvailable` and Linux PSI (`memory.pressure`), and uses learned `memory.peak` history to override bad guesses.
- **Priority classes with nomination and cheap preemption.** Four strict classes (`ship` > `check` > `explore` > `idle`). When high-priority work cannot fit, Takt nominates a host atomically so nothing steals the slot, selects the victim with the least elapsed work invested, and on Linux freezes it with `cgroup.freeze` plus `memory.reclaim` instead of killing progress.
- **Per-kind placement by learned durations.** Takt records wall time per `(job_kind, machine)`, prefers the fastest healthy host for that kind, and enforces machine-side constraints (such as `deny_features: [browser]` on slow laptops).
- **Backfill with p80 windows.** Smaller checks fill gaps ahead of a reserved head-of-line job only when their measured p80 duration finishes before the reservation starts.
- **Fail-fast groups and supersede keys.** Shared `group_id` with `fail_fast` cancels doomed siblings across every machine immediately; `supersede_key` cancels stale runs the moment a newer commit arrives.
- **In-flight deduplication and short-TTL pass caching.** Identical queued or running jobs merge into one run; recent clean passes return immediately unless `--no-cache` is set.
- **Infrastructure retries and cooldown.** Signal exits, SSH drops, and crash patterns retry once on a different host; two consecutive infrastructure failures put a host into cooldown.
- **Push, not poll.** Commands finishing under 10 seconds return inline from MCP `submit`; longer runs push completion or unblock `takt wait`.

## Why it is called Takt

In lean manufacturing, **takt time** is the pace a production line is designed to run at so work flows steadily without pileups or idle stations. Takt applies two companion ideas to a fleet of coding agents: **jidoka** (stop the line the instant a defect appears, via cross-machine fail-fast) and **andon** (every station's real capacity, reservations, and wasted machine-hours visible in one `takt status` call).
