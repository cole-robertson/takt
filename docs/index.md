---
layout: home
title: Takt
seo:
  title: The agent-native job scheduler for your software factory
description: "The agent-native job scheduler for your software factory. Your coding agents hand it builds and tests; it runs them on the right machine of yours, at the right time, and tells them when they're done."
permalink: /
hero:
  name: Takt
  text: The agent-native job scheduler for your software factory
  tagline: Your coding agents hand it builds and tests; it runs them on the right machine of yours, at the right time, and tells them when they're done.
  actions:
    - theme: brand
      text: Install and Quick Start
      link: /install-and-quickstart/
    - theme: alt
      text: Why Not Just SSH?
      link: /why-not-ssh/
    - theme: alt
      text: Read the Design
      link: /design/
  image:
    light: /assets/images/mark-light.svg
    dark: /assets/images/mark-dark.svg
    alt: Takt
    width: 240
    height: 240
features:
  - title: Place by fit, never degrade silently
    details: Machines probe their own OS, cores, live MemAvailable, Linux PSI, GPUs, and features. Slow hosts can deny browser tests so clean commits never time out on the wrong box.
  - title: Priorities, nomination, and cheap preemption
    details: Four strict classes (ship, check, explore, idle). Higher classes nominate a machine atomically and freeze lower-class jobs with cgroup.freeze and memory.reclaim instead of killing work.
  - title: Stop waste across machines
    details: Shared group_id with fail-fast cancels sibling runs the instant one half fails. Supersede keys cancel stale runs when a new commit lands. In-flight duplicates merge into one run.
  - title: Learned speed and peak RAM
    details: Takt records wall time and cgroup memory.peak per job kind and machine. Placement picks the fastest healthy host, backfill uses p80 durations, and bad agent RAM guesses are corrected automatically.
  - title: Zero worker daemons, zero open ports
    details: Dedicated Ed25519 SSH key, no password-manager stalls, no Raft or mTLS PKI. takt add copies one static binary for the remote OS/arch and probes it in seconds.
  - title: Built for coding agents
    details: Native MCP server and CLI. Short jobs return inline in under 10 seconds; longer jobs push results back without polling. Readable in an afternoon (~3,500 lines of Go).
---

## One command to install

```sh
curl -fsSL https://takt.now/install | sh
```

Add any machine you can reach over SSH:

```sh
takt add --name mac-mini mac-mini.local
takt add --name laptop --deny-features browser laptop.local
takt machines
```

Submit a split test suite with cross-machine fail-fast:

```sh
takt submit --priority ship --cores 8 --mem 8G --group ci-a1b2c3 --fail-fast -- bin/rails test
takt submit --priority ship --cores 8 --mem 8G --group ci-a1b2c3 --fail-fast -- bin/rails test:system
```

## From raw agents to a scheduled fleet

1. **No queue (the default):** Claude Code, Codex, and friends launch builds and tests wherever they sit. Parallel runs exhaust RAM, the OOM killer takes out a test run or agent session, and your other machines sit idle.
2. **A local queue:** A per-machine lock or memory guard stops OOM kills, but leaves head-of-line blocking, priority inversion, poor placement, duplicate runs, and polling. On one five-machine fleet with a queue (370 CI runs, 101 machine-hours over nine days), **51% of all machine-hours still went to runs that failed**.
3. **Takt:** One scheduler across all your machines that fixes both. [Read why Takt exists](/why-takt/).
