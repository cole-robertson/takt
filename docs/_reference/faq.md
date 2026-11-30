---
layout: default
title: FAQ
nav_order: 3
description: Common questions about Windows, Docker, Nomad, security, and architecture choices.
---

# Frequently Asked Questions

## Why the name?

*Takt* is German for beat, measure, or cycle (from Latin *tactus*, touch), and in lean manufacturing **takt time** is the pace a line must run at to meet demand. See the full etymology in [Why it is called Takt]({{ '/why-takt/#why-it-is-called-takt' | relative_url }}).

## Why not just use HashiCorp Nomad?

Takt and Nomad now have a similar shape: a coordinator, a worker on every machine that dials in, containers and VMs, and placement by what a job needs. Nomad is the more mature system, with highly available servers, ACLs, a web UI and years of production use. Takt is built for a different fleet: the laptops, workstations and Macs your agents already work on, rather than servers set aside for jobs.

1. **Placement on real use.** Nomad places jobs by the resources they ask for. Agents ask for far more than they use, so a fleet scheduled by asks sits mostly idle. Takt learns each kind of job's real CPU and peak memory, places on what machines are actually using, and refuses a job that asks for more memory than any machine has.
2. **Sessions come first.** On a machine where people and agents work, Takt runs agent sessions in a protected systemd slice and every job in its own capped scope in a slice that is reclaimed first, so memory pressure stops a job, never a session. Nomad caps each task, but it assumes the machine belongs to it.
3. **Machines that sleep.** Takt puts idle machines to sleep, wakes them with Wake-on-LAN when queued work needs them, and shows them as asleep rather than offline. To Nomad, a sleeping machine is a lost node.
4. **Macs.** Takt runs every macOS job in a fresh Tart VM and Linux containers in a Linux VM it starts on demand, on a stock Mac with FileVault on. Nomad has no Tart driver.
5. **Agent semantics.** Nomad does not know about coding agents, MCP, shipping your uncommitted changes, in-flight job deduplication, `supersede_key`, cross-machine `group_id` fail-fast, or per-project devcontainer images.
6. **Licensing.** In August 2023 HashiCorp moved Nomad from MPL 2.0 to the Business Source License 1.1, which restricts competing offerings. Takt is licensed under the AGPL-3.0.

## Does Takt use Docker?

Yes, always: most projects already have a Dockerfile or a devcontainer, so Takt runs each job in that image instead of asking every machine to install the project's tools. A Mac takes Linux jobs in a Linux VM of its own, and Mac builds that need macOS or Xcode in a fresh macOS VM. The one exception is `--here`, for jobs that need this machine's own running services or devices: it runs in the checkout as it is, in a systemd scope capped at the job's memory. See the [`takt.toml` reference](takt-toml.html).

## What about Windows and FreeBSD?

0.1.0 ships static binaries for Linux (`amd64`, `arm64`), macOS (`amd64`, `arm64`), Windows (`amd64`, `arm64`), and FreeBSD (`amd64`, `arm64`).

On Windows, the client and SSH worker run natively over Windows OpenSSH Server and enforce memory limits and process-tree teardown with Windows Job Objects (`JOB_OBJECT_LIMIT_JOB_MEMORY` and `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`). Install with `irm https://takt.now/install.ps1 | iex` or Scoop.

The coordinator service currently requires a Unix domain socket and runs on Linux (`systemd --user`) and macOS (`launchd`). Running the coordinator itself on Windows is planned for a later release.

## How does Takt handle security and SSH keys?

- `takt init` generates a dedicated Ed25519 key (`~/.ssh/takt_ed25519`) separate from your personal or hardware-backed keys, so a locked password manager never stalls your build fleet.
- Workers run **no daemon** and open **no new network ports**. Everything travels over standard SSH (LAN, Tailscale, WireGuard, or VPN).
- The coordinator's local API listens only on a `0600` Unix domain socket (`~/.local/state/takt/coord.sock`), never on TCP.

## Why Go and SQLite?

Go compiles a single static binary (`CGO_ENABLED=0`) for every target OS and architecture from one machine, ships a mature SSH client (`golang.org/x/crypto/ssh`) and official MCP SDK, and pairs cleanly with pure-Go SQLite (`modernc.org/sqlite`). There is no external database server to install or maintain, and the entire codebase stays small enough to read in an afternoon.

## Does Takt replace a merge queue?

No. Takt is the execution layer beneath your landing queue or CI scripts. Your merge queue submits batches to Takt at `ship` priority with `group_id` and `fail_fast: true`, while coding agents submit their own checks at `check` priority.
