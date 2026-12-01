---
layout: default
title: Why Takt exists
nav_order: 1
redirect_from:
  - /why-not-ssh/
description: The three stages of running coding agents (no queue, a local queue, and Takt) and the scheduling failure modes at each step.
---

# Why Takt exists

Most engineers running coding agents across more than one session walk through the same three stages.

## Stage 1: No queue (the default)

Claude Code, Codex, and similar agents run builds and tests directly where they sit. Nothing coordinates them.

- **Oversubscription and OOM kills.** Three agents finish edits within ten seconds of each other and each launches a parallel test suite or compiler. Memory runs out, the kernel OOM killer terminates a test run, an agent session, or your desktop, and the machine becomes unusable for anything else.
- **Stranded capacity.** An agent only uses the machine its terminal is on. Your Mac mini, spare Linux box, or second laptop sits at 0% CPU while your workstation thrashes.
- **Orphaned jobs.** A build or test suite started inside a session outlives it or holds a lock overnight when the session dies.

## Stage 2: A simple local queue

Careful engineers build a per-machine semaphore, a load-average check, or a memory-admission wrapper. That stops OOM kills, and immediately exposes the next set of failure modes.

- **Admission races.** A 1-minute load average is a trailing snapshot, not a reservation. Two jobs check an idle host and both start at once.
- **Head-of-line blocking.** A large or stalled job holds the queue while short, fast checks sit behind it.
- **Priority inversion.** An agent's exploratory check or benchmark starves a release or landing-queue build waiting for the fastest host.
- **Poor placement.** Sending timing-sensitive work (headless browser suites, integration tests) to a slow host causes assertion timeouts on clean commits.
- **Wasted work.** Superseded runs from an older commit, duplicate runs of the exact same check, and sibling halves still burning cores on another machine after the first half already failed.
- **Infrastructure faults masquerading as regressions.** A crashed browser (`invalid session id`), dropped SSH session, or transient timeout exits non-zero and looks like broken code.
- **Polling.** Agents burn turns and context asking "done yet?" instead of being notified.

Even with a queue in place, these failures dominate. On one five-machine fleet running ten coding agents over nine days (370 CI runs, 101 machine-hours), **51% of all machine-hours went to runs that failed**: 27% real failures sinking batches, 13% flaky tests, and 11% infrastructure timeouts and connection drops. Median submit-to-land time was 20 minutes; the slowest tenth took over an hour.

## Stage 3: Takt

Takt is one scheduler across all your machines that fixes Stage 1 and Stage 2 together:

- **Admission by reservation, plus a real memory floor.** Takt reserves cores, RAM and GPU memory before a job starts, checks each machine's live `MemAvailable` and Linux PSI (`memory.pressure`, read outside Takt's own job slices, so a job stalled at its own cap doesn't hold the machine), and caps every job at its memory. Agents can leave the size out: Takt learns each job's peak memory and cores from its past runs.
- **Placement by needs.** A job says what it needs (`darwin`, `cuda`, `vaapi`, `arm64`, memory, cores), never which machine. Takt puts it on the fitting machine with the most room left, so work spreads across the fleet. When the only awake machine would have to overcommit its cores, Takt wakes a sleeping one instead.
- **Priorities.** Four classes, `P0` (landing) to `P3` (idle). The queue runs by priority, then age. A big job that has to wait doesn't hold up smaller ones that fit somewhere.
- **Isolation.** Every job runs in the project's own container image, or in a fresh macOS VM, with your uncommitted changes. Nothing is installed on the machines' hosts.
- **Fail-fast groups and supersede keys.** A shared `group_id` with `fail_fast` cancels doomed siblings across every machine; `supersede_key` cancels stale runs the moment a newer one arrives. Identical jobs already in flight are joined, not run twice.
- **Infrastructure retries.** A lost machine, a signal exit or a known crash pattern retries once on another machine, and is never blamed on the commit.
- **Push, not poll.** Commands finishing under 10 seconds return inline from MCP `run`; longer runs unblock `takt run` or `takt wait` when they end.

## Why not just SSH?

An agent with SSH can run a command on another machine. Ten agents with SSH can't share one: two of them check `uptime`, both see an idle box, and both start a 14 GB test suite on it. Nobody knows what the other machines are doing, which run is stale, or that the other half of a split suite already failed.

Takt doesn't use SSH at all. Each machine runs a worker that dials out to the coordinator and keeps one connection open. See [Machines](/machines/) for how a machine joins.

## Why it is called Takt

*Takt* is German. In everyday speech it means the beat and the bar (measure) in music: *im Takt* means in time, and a conductor's baton is a *Taktstock*. In engineering it also means a cycle or stroke, as in *Viertaktmotor* (four-stroke engine). By a happy coincidence, it also means tact (*Taktgefühl*, *taktvoll*).

The word comes from Latin *tactus*, meaning "touch" (from *tangere*, to touch). In Renaissance music theory and performance, the *tactus* was the steady downward and upward motion of the hand by which a director marked the beat and kept polyphonic voices together.

In manufacturing, **takt time** is how often a finished unit must leave the line to meet demand: available working time divided by units demanded (480 minutes and 240 units gives a takt of 2 minutes). It is not cycle time: cycle time is how long a step takes, while takt is how often a unit must finish. The term *Taktzeit* was used in the German aircraft industry in the 1930s, where airframes moved between stations at a fixed beat, and Toyota later made it central to the Toyota Production System alongside just-in-time, *jidoka* (a machine stops itself when a defect appears), and *andon* (the cord and display that halt the line and make problems visible). "Takt time" in English is a hybrid loan translation of German *Taktzeit* (*Takt* plus *time*); Japanese borrowed it as タクトタイム (*takuto taimu*).

Takt applies the same idea to a fleet of development machines. Your coding agents' jobs are the demand; your machines are the capacity. Takt keeps builds and tests flowing at the pace the fleet can sustain, with no idle station and no wasted work nobody needs. Cross-machine fail-fast is the *andon* cord.

Sources: [DWDS: Takt](https://www.dwds.de/wb/Takt), [Lean Enterprise Institute: Takt Time](https://www.lean.org/lexicon-terms/takt-time/), [Lean Enterprise Institute: Jidoka](https://www.lean.org/lexicon-terms/jidoka/), [Lean Enterprise Institute: Andon](https://www.lean.org/lexicon-terms/andon/).
