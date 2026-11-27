---
layout: default
title: Why Takt Exists
published: false
description: The real 9-day measurement of ten coding agents across four machines that led to Takt.
---

# Why Takt Exists

On 2026-11-27, one coordinator agent ran about ten builder agents on a production Rails codebase across four machines: a 24-core Linux desktop (`chalk`), a Mac mini, a MacBook Air, and a Linux laptop (`zenbook`).

Work waited hours to land. Almost none of it was a lack of computers.

## Nine days of real numbers

Before writing a line of Takt, we measured the landing queue from 2026-11-19 to 2026-11-27 (467 queue entries, 370 completed CI runs, 101.40 machine-hours):

| Category | Runs | Machine-Hours | Share |
| :--- | ---: | ---: | ---: |
| **Total machine-hours spent** | **370** | **101.40h** | **100.0%** |
| Productive (passed and landed) | 182 | 49.28h | 48.6% |
| Wasted: real failure sinking batches | 107 | 27.65h | 27.3% |
| Wasted: flaky failure | 46 | 12.86h | 12.7% |
| Wasted: infrastructure failure | 35 | 11.61h | 11.5% |
| **Total wasted** | **188** | **52.12h** | **51.4%** |

Queued-to-landed latency was **20m21s** at the median and **1h11m41s** for the slowest tenth (max 2h58m43s).

## What actually went wrong

1. **Wrong machine.** Browser tests were sent to the MacBook Air and the zenbook whenever `chalk` looked busy. They timed out (`condition was not met within 10 seconds`) on clean commits: 22 infrastructure-timeout runs in nine days.
2. **No priorities.** Builder agents ran their own full test suites on `chalk` while the landing queue needed it. Work that ships should always beat an agent checking itself.
3. **Admission by load average.** A 1-minute load average is a snapshot of the past, not a reservation. Two jobs looked at the same idle machine and both started at once.
4. **No cross-machine cancellation.** When one half of a split test run failed at minute 3, the other half kept burning cycles on a second machine for another 7 minutes.
5. **Infrastructure failures looked like broken code.** A crashed Chrome session (`invalid session id`), an SSH drop, or a locked password manager stalled or rejected clean changes.
6. **Duplicate work and polling.** Agents ran the same check multiple times on the same commit and spent turns polling "done yet?".
7. **Heavy work inside agent sessions.** Test suites running inside an agent's own cgroup got the agent session OOM-killed.

## What Takt changes

Takt puts one small scheduler in front of the machines you already own:

- **Place by fit, never degrade silently.** Machines advertise probed features and machine-side constraints (such as `deny_features: [browser]` on slow laptops).
- **Reserve cores and RAM, plus a live `MemAvailable`/PSI floor.** No two jobs race for the same idle box, and non-Takt processes (desktop, Postgres, agents) stay safe.
- **Strict priority classes (`ship` > `check` > `explore` > `idle`).** Shipping work can nominate a machine and freeze lower-class jobs (`cgroup.freeze` + `memory.reclaim` on Linux) instead of killing them.
- **Stop waste early.** Shared `group_id` with `fail_fast` cancels sibling jobs across machines immediately; `supersede_key` cancels stale runs; identical in-flight jobs merge into one run.
