---
layout: default
title: Your first job
nav_order: 4
description: Run a build or a test suite through Takt, see where it ran and what it used, and name it in takt.yml.
---

# Your first job

From a project with a `.devcontainer/` or a `Dockerfile` (without one, its jobs run only on your machine: see [No image yet?](#no-image-yet)):

```sh
takt run --name "webapp: tests" -- bin/rails test
```

Takt snapshots your checkout, uncommitted changes included, and runs the command in the project's image on whichever machine has the most room. `takt run` streams the log, then prints what the job used and exits with its code:

```text
takt: 20261201-142210-8c1f3a2e done (exit 0; used 3.1G of 8G asked, 4.7 of 6 cores, 1m36s, [ship 0.4s, checkout 0.9s, run 1m35s] on build-box)
```

Open `http://127.0.0.1:7742` on the coordinator to watch it on the dashboard.

## Say what it needs

Never name a machine. Say what the job needs, and Takt finds one:

```sh
takt run --name "ios: tests" --feature xcode -- xcodebuild test
takt run --name "cli: windows" --feature windows -- cargo test
takt run --name "video: render" --feature nvenc --gpu-mem 8000 -- script/render
```

Leave out `--mem` and `--cores` for a job you run often: Takt sizes it from its past runs. `--priority P0` to `P3` sets its class; `P1` is the default.

## Name it

Put the jobs a project runs again and again in a [`takt.yml`](/takt-yml/), then run them by name:

```yaml
jobs:
  test: { run: bin/rails test, mem: 6G }
  ios:  { run: xcodebuild test, runs-on: [darwin, xcode] }
```

```sh
takt run test
```

`takt init` writes a commented `takt.yml` for the project.

## No image yet?

A project with neither a devcontainer nor a Dockerfile runs `--here`: only on the submitting machine, in the checkout as it is, while your other machines sit idle. `takt run`, the agent hook and the dashboard say so. Create `.devcontainer/devcontainer.json` and `.devcontainer/Dockerfile` with the project's build and test tools (for amd64 and arm64), and its jobs run on every machine. Tools only tests need, such as a browser, belong there rather than in a production image. Your agents do this when the project has none: the Takt skill tells them how.

Next: [Run jobs from agents](/agents/).
