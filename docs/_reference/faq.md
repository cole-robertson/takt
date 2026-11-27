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

Nomad is great for server clusters, but it is a heavy fit for a personal or small-team fleet of laptops and workstations:

1. **Operational overhead.** Nomad requires persistent agent daemons on every machine, Raft consensus, Serf gossip, open network ports, and mTLS certificates. Takt runs over SSH with a single static binary and zero worker daemons.
2. **Licensing.** In August 2023, HashiCorp moved Nomad from MPL 2.0 to the Business Source License (BSL) 1.1, which restricts commercial or competitive offerings. Takt is MIT-licensed.
3. **Agent-native semantics.** Nomad does not know about coding agents, MCP, in-flight job deduplication, `supersede_key`, cross-machine `group_id` fail-fast, or learned per-job-kind speed and peak RAM.

## Does Takt require Docker?

No. Takt runs commands natively in your existing toolchains (`mise`, Ruby, Go, Rust, Node, Xcode, Android SDK) and enforces memory and CPU limits natively using Linux `systemd-run --user --scope` (cgroup v2), macOS `taskpolicy`, and Windows Job Objects. If a project wants Docker, its command or environment prepare step can call `docker` directly, and machines with Docker automatically advertise the `docker` feature.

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
