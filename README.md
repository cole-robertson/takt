<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/final/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="brand/final/logo-light.svg">
    <img alt="Takt" src="brand/final/logo-light.svg" height="40">
  </picture>
</p>

**The job scheduler for coding agents, across every computer you own.**

You start an agent. It starts subagents. Each runs a build or a test suite, all at once, and your machine runs out of memory while the Mac mini in the next room sits idle. Takt fixes both: agents hand it their jobs, and it runs each one in a container or VM on whichever of your machines has room, without ever taking down the one you are using.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/images/dashboard-dark.webp">
  <img alt="The Takt dashboard: machines with live stats, reserved cores and memory, running jobs by priority, and the queue (example data)" src="docs/assets/images/dashboard-light.webp">
</picture>

- **Protects your machine.** Memory caps, cgroup slices that shield agent sessions, admission on measured free memory and pressure.
- **Uses all your machines.** Linux, macOS and Windows join with one line. Jobs spread to the machine with the most room.
- **Every OS, nothing installed.** Jobs run in the project's container, a fresh macOS VM or a fresh Windows 11 VM. On a Windows machine, Linux containers run in WSL2.
- **Sleeps and wakes machines.** Idle machines sleep; Wake-on-LAN brings them back for work.
- **Interactive mode.** Keep using a machine while it runs jobs at the lowest priority.
- **Learns job sizes.** Leave out `--mem` and Takt sizes from history; over-ask and it tells the agent what the job really uses. A job that hits its cap runs again with more.
- **Agent-native.** A CLI that blocks until the job ends, and an MCP server.

## Install

```sh
curl -fsSL https://takt.now/install | sh
```

Run it on each machine. On Linux it installs the `takt` package from Takt's signed repository, with Docker and git; on a Mac it uses Homebrew. The first machine starts your fleet; the next ones find it on your network or tailnet and join once you approve the code they show (`takt approve <code>`, or the dashboard).

## Run

```sh
takt run --name "webapp: tests" -- bin/rails test
takt run --name "ios: tests" --feature xcode -- xcodebuild test
```

Say what a job needs, never which machine. Name recurring jobs in an optional [`takt.yml`](https://takt.now/takt-yml/).

## Learn more

[takt.now](https://takt.now): [install](https://takt.now/installing/), [your first job](https://takt.now/first-job/), [add machines](https://takt.now/add-machines/), [run Takt safely](https://takt.now/safety/), [how scheduling works](https://takt.now/scheduling/), [FAQ](https://takt.now/faq/). Design notes: [DESIGN.md](DESIGN.md).

Build from source and release steps: [CONTRIBUTING.md](CONTRIBUTING.md).

AGPL-3.0. Copyright Carmine Paolino.
