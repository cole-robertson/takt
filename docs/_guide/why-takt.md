---
layout: default
title: Why Takt Exists
nav_order: 1
description: The three stages of running coding agents (no queue, a local queue, and Takt) and the scheduling failure modes at each step.
---

# Why Takt Exists

Most engineers running coding agents across more than one session walk through the same three stages.

## Stage 1: No queue (the default)

Claude Code, Codex, and similar agents run builds and tests directly where they sit. Nothing coordinates them.

- **Oversubscription and OOM kills.** Three agents finish edits within ten seconds of each other and each launches a parallel test suite or compiler. Memory runs out, the kernel OOM killer terminates a test run, an agent session, or your desktop, and the machine becomes unusable for anything else.
- **Stranded capacity.** An agent only uses the machine its terminal is on. Your Mac mini, spare Linux box, or second laptop sits at 0% CPU while your workstation thrashes.
- **Orphaned jobs.** A build or test suite started inside a session outlives it or holds a lock overnight when the session dies.

## Stage 2: A simple local queue

Careful engineers build a per-machine semaphore, a load-average check, or a memory-admission wrapper. That stops OOM kills, and immediately exposes the next set of failure modes.

- **Admission races.** A 1-minute load average is a trailing snapshot, not a reservation. Two jobs check an idle host and both start at once.
- **Head-of-line blocking.** A large or stalled job holds the queue while short, fast checks sit behind it with no backfill window.
- **Priority inversion.** An agent's exploratory check or benchmark starves a release or landing-queue build waiting for the fastest host.
- **Poor placement.** Sending timing-sensitive work (headless browser suites, integration tests) to a slow host causes assertion timeouts on clean commits.
- **Wasted work.** Superseded runs from an older commit, duplicate runs of the exact same check, and sibling halves still burning cores on another machine after the first half already failed.
- **Infrastructure faults masquerading as regressions.** A crashed browser (`invalid session id`), dropped SSH session, or transient timeout exits non-zero and looks like broken code.
- **Polling.** Agents burn turns and context asking "done yet?" instead of being notified.

Even with a queue in place, these failures dominate. On one five-machine fleet running ten coding agents over nine days (370 CI runs, 101 machine-hours), **51% of all machine-hours went to runs that failed**: 27% real failures sinking batches, 13% flaky tests, and 11% infrastructure timeouts and connection drops. Median submit-to-land time was 20 minutes; the slowest tenth took over an hour.

## Stage 3: Takt

Takt is one scheduler across all your machines that fixes Stage 1 and Stage 2 together:

- **Admission by reservation, plus a real memory floor.** Accounts for reserved cores, RAM, and GPU memory before launch, checks live `MemAvailable` and Linux PSI (`memory.pressure`), enforces native OS limits (`systemd-run --user --scope` on Linux, `taskpolicy` on macOS), and overrides bad agent RAM guesses with learned `memory.peak` history.
- **Priority classes with nomination and cheap preemption.** Four strict classes (`ship` > `check` > `explore` > `idle`). High-priority work nominates a host atomically so nothing steals the slot, selects the victim with the least elapsed work invested, and on Linux freezes it with `cgroup.freeze` plus `memory.reclaim` instead of killing progress.
- **Per-kind placement by learned durations.** Records wall time per `(job_kind, machine)`, picks the fastest healthy host for that kind, and respects machine-side constraints (such as `deny_features: [browser]` on slow laptops).
- **Backfill with p80 windows.** Smaller checks fill gaps ahead of a reserved head-of-line job only when their measured p80 duration finishes before the reservation starts.
- **Fail-fast groups and supersede keys.** Shared `group_id` with `fail_fast` cancels doomed siblings across every machine immediately; `supersede_key` cancels stale runs the moment a newer commit arrives.
- **In-flight deduplication and short-TTL pass caching.** Identical queued or running jobs merge into one run; recent clean passes return immediately unless `--no-cache` is set.
- **Infrastructure retries and cooldown.** Signal exits, SSH drops, and crash patterns retry once on a different host; two consecutive infrastructure failures put a host into cooldown.
- **Push, not poll.** Commands finishing under 10 seconds return inline from MCP `submit`; longer runs push completion or unblock `takt wait`.

## Why it is called Takt

In lean manufacturing, **takt time** is the pace a production line is designed to run at so work flows without pileups or idle stations. Takt pairs that with **jidoka** (stop the line the instant a defect appears, via cross-machine fail-fast) and **andon** (every station's real capacity, reservations, and wasted machine-hours visible in one `takt status` call).
