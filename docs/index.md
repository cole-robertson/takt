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
      text: Install and quick start
      link: /install-and-quickstart/
    - theme: alt
      text: Why Takt
      link: /why-takt/
    - theme: alt
      text: Read the design
      link: /design/
  image:
    light: /assets/images/mark-light.svg
    dark: /assets/images/mark-dark.svg
    alt: Takt
    width: 240
    height: 240
features:
  - title: Needs, never machines
    details: A job says what it needs (macOS, a GPU, an architecture, memory, cores). Takt places it on the fitting machine with the most room left, and wakes a sleeping one rather than overload an awake one.
  - title: Every job in its own box
    details: Jobs run in the project's own container image, or in a fresh macOS VM. One machine builds the image and pushes it to Takt's registry; the others pull it.
  - title: Sized from real use
    details: Takt learns each job's peak memory and cores from its past runs, so agents can leave the size out. A request no machine can give runs with the most one can, and says so.
  - title: Stop waste across machines
    details: A failing job in a group cancels its siblings on every machine. A newer run supersedes a stale one. Identical jobs already running are joined, not run twice.
  - title: Machines join with one command
    details: Workers dial out to the coordinator over TLS. No SSH, no open ports on workers. Takt can put idle machines to sleep and wake them with Wake-on-LAN when work comes in.
  - title: Built for coding agents
    details: A CLI and an MCP server. Short jobs answer inline; longer ones block until done, so agents never poll. Secrets are sealed to the worker that runs the job.
---

## Get started

```sh
curl -fsSL https://takt.now/install | sh
```

On the first machine it starts your fleet; on the next ones it finds that fleet and joins it once you approve the code it shows. Windows: `irm https://takt.now/install.ps1 | iex`.

Then run jobs from any project:

```sh
takt run --name "myapp: tests" -- bin/rails test
takt run --name "myapp: ios" --feature xcode -- xcodebuild test
```

## From raw agents to a scheduled fleet

1. **No queue (the default):** Claude Code, Codex and friends launch builds and tests wherever they sit. Parallel runs exhaust RAM, the OOM killer takes out a test run or an agent session, and your other machines sit idle.
2. **A local queue:** A per-machine lock or memory guard stops OOM kills, but leaves head-of-line blocking, priority inversion, poor placement, duplicate runs and polling. On one five-machine fleet with a queue (370 CI runs, 101 machine-hours over nine days), **51% of all machine-hours still went to runs that failed**.
3. **Takt:** One scheduler across all your machines that fixes both. [Read why Takt exists](/why-takt/).
