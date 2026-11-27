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
    src: /assets/images/logo.svg
    alt: Takt
    width: 220
    height: 220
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

## The cost of uncoordinated agents

On one five-machine fleet running ten coding agents over nine days (370 CI runs, 101 machine-hours), **51% of all machine-hours went to runs that failed** (27% real failures sinking batches, 13% flakes, 11% infrastructure timeouts and drops). Almost none of the delay was a lack of hardware. It was poor placement, priority inversion, load-average admission races, and zero cross-machine cancellation. [Read why Takt exists](/why-takt/).
