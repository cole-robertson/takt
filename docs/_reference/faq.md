---
layout: default
title: FAQ
nav_order: 3
description: Common questions about Nomad, Docker, Windows, security, and architecture choices.
---

# Frequently asked questions

## Why the name?

*Takt* is German for beat, measure, or cycle (from Latin *tactus*, touch), and in lean manufacturing **takt time** is the pace a line must run at to meet demand. See the full etymology in [Why it is called Takt]({{ '/why-takt/#why-it-is-called-takt' | relative_url }}).

## Why not just use HashiCorp Nomad?

Takt and Nomad now have a similar shape: a coordinator, a worker on every machine that dials in, containers and VMs, and placement by what a job needs. Nomad is the more mature system, with highly available servers, ACLs, a web UI and years of production use. Takt is built for a different fleet: the laptops, workstations and Macs your agents already work on, rather than servers set aside for jobs.

1. **Placement on real use.** Nomad places jobs by the resources they ask for. Agents ask for far more than they use, so a fleet scheduled by asks sits mostly idle. Takt learns each kind of job's real CPU and peak memory, places on what machines are actually using, and runs a job that asks for more than any machine has with the most one can give.
2. **Sessions come first.** On a machine where people and agents work, Takt runs agent sessions in a protected systemd slice and every job in its own capped scope in a slice that is reclaimed first, so memory pressure stops a job, never a session. Nomad caps each task, but it assumes the machine belongs to it.
3. **Machines that sleep.** Takt puts idle machines to sleep, wakes them with Wake-on-LAN when queued work needs them, and shows them as asleep rather than offline. To Nomad, a sleeping machine is a lost node.
4. **Macs.** Takt runs every macOS job in a fresh Tart VM and Linux containers in a Linux VM it starts on demand, on a stock Mac with FileVault on. Nomad has no Tart driver.
5. **Agent semantics.** Nomad does not know about coding agents, MCP, shipping your uncommitted changes, in-flight job deduplication, `supersede_key`, cross-machine `group_id` fail-fast, or per-project devcontainer images.
6. **Licensing.** In August 2023 HashiCorp moved Nomad from MPL 2.0 to the Business Source License 1.1, which restricts competing offerings. Takt is licensed under the AGPL-3.0.

## Does Takt use Docker?

Yes, always: most projects already have a Dockerfile or a devcontainer, so Takt runs each job in that image instead of asking every machine to install the project's tools. A Mac takes Linux jobs in a Linux VM of its own, and Mac builds that need macOS or Xcode in a fresh macOS VM. The one exception is `--here`, for jobs that need this machine's own running services or devices: it runs in the checkout as it is, in a systemd scope capped at the job's memory. See the [`takt.yml` reference](/takt-yml/).

## What about Windows?

Windows-native jobs (`--feature windows`) run in a fresh Windows 11 VM per job on Linux KVM hosts, the way macOS jobs run in Tart VMs, each on a Takt worker of its own inside the VM. One host builds the Windows 11 Pro image from Microsoft's download servers and the others pull it from the coordinator. A Windows machine can join too and runs them natively, faster than a VM boots; Takt prefers it when it's online. Cross-compiling in a Linux image (for example with `cargo-xwin`) still works and needs no VM. See [Machines](/machines/#windows).

The coordinator and workers run on Linux and macOS.

## How does Takt handle security?

- A machine joins with a one-time token from `takt join-command`. Its installer is downloaded from the coordinator over TLS pinned to the coordinator's key.
- Workers dial out to the coordinator over that pinned TLS connection and open no ports. Takt uses no SSH and no SSH keys.
- `takt remove` revokes a machine's token; the worker uninstalls itself when it next connects.
- On the coordinator's machine the CLI and MCP reach it through a `0600` Unix socket (`coord.sock` in Takt's state directory). On other joined machines they use HTTPS on the workers' port, with the worker's token and the pinned key; an unknown or revoked token is refused.
- Secrets are sealed to the one worker that runs the job. See [Code shipping and secrets](/code-and-secrets/).

## Why Go and SQLite?

Go builds one static binary (`CGO_ENABLED=0`) for every OS and architecture from one machine, and has an official MCP SDK. Pure-Go SQLite (`modernc.org/sqlite`) means no database server to install or run.

## Does Takt replace a merge queue?

No. Takt is the execution layer beneath your landing queue or CI scripts. Your merge queue submits batches to Takt at `P0` priority with `group_id` and `fail_fast: true`, while coding agents submit their own checks at `P1`.
