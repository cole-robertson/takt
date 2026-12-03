---
layout: default
title: Run Takt safely
nav_order: 6
description: What a job can touch on each OS, how jobs are bounded, how machines join and talk, and what to trust.
---

# Run Takt safely

Takt runs other people's code, and your agents', on your own computers. This page says what that code can reach, and what Takt does about it.

## What a job can touch

| Where | The job runs | It can touch |
| :--- | :--- | :--- |
| Linux, container job | in the project's container, as a non-root user | its checkout, its project's caches, the network, the secrets its project declares |
| Mac, macOS job | in a fresh Tart VM, deleted after | its checkout, shared into the VM, and the network |
| Mac or Windows, container job | in the Linux VM's container (Tart on a Mac, WSL2 on Windows) | its checkout and caches inside the VM, and the network |
| Windows, job in a VM | in a fresh Windows 11 VM, deleted after | its checkout and the network |
| Windows, native job | as the account Takt runs as (`takt` on a system install), in a Job Object | whatever that account can |
| Linux or Mac, `--here` job | as you, in your checkout | whatever your user can |

Linux jobs run in containers on the machine's own Docker, so Takt's account uses Docker the way any developer's account does. For code you don't trust, use machines you treat as disposable, or Takt's VMs.

`--here` and native Windows jobs are not sandboxed: use them for jobs you'd run yourself.

## The takt account

By default on Linux and Windows (and on a Mac with `--whole-machine`), Takt runs for the whole machine, as an unprivileged account of its own, `takt`: it runs the services and the jobs, and owns Takt's state, caches and programs. Jobs don't run as you, so a job can't read your home. The person who installed Takt is in the group `takt`, which lets them reach the coordinator's socket, deploy builds and restart Takt's services; `sudo takt system add-user <name>` adds someone else.

A `--here` job does run as you, in your checkout: on Linux and macOS the installer adds a sudo rule for exactly that. On a Windows system install a `--here` job is refused, since a service account can't act as you. `--user` installs Takt for you alone instead, as before.

## How jobs are bounded

On every OS, jobs run inside hard limits, so they can't take the memory your session needs:

| Where | Memory | CPU |
| :--- | :--- | :--- |
| Linux, container job | Docker `--memory`, with swap capped at the same value | `--cpu-shares` from its cores and priority |
| Linux, `--here` job | a systemd scope in `takt-jobs.slice` with `MemoryMax`, and `MemorySwapMax=0` so it can't swap beyond its cap | `CPUWeight` from its cores and priority |
| Mac, macOS job | the VM's size: the job's memory and cores (at least 4 GB and 2) | the VM's cores |
| Mac, container job | `--memory`, inside the Linux VM's fixed size | `--cpu-shares` |
| Windows, native job | the Job Object's memory limit | the lowest weight in Interactive mode |
| Windows job in a VM | the VM's size (at least 4 GB and 2 cores), and a Job Object inside | the VM's cores |
| Windows, container job | `--memory`, inside what WSL gives its VM | `--cpu-shares` |
| Mac, `--here` job | none: there is no systemd on a Mac, and the job says so | none |

On Linux a job that reaches its cap is stopped whole, not a process at a time: a `--here` job's scope has `OOMPolicy=kill` (its `memory.oom.group` on systemd older than 253), and the worker kills a container job's container at the first process the kernel kills in it. The job ends as a cap hit and runs again once with more memory.

On Linux, agent sessions get more: `takt agent` and `takt protect --self` put them in `takt-agents.slice` with a `MemoryLow` guarantee, jobs run in slices that systemd-oomd stops first, and the parent `takt.slice` is capped at about 90% of memory. macOS and Windows have no equivalent mechanism, so there the protection is the jobs' hard limits. [Interactive mode](/sleep-and-wake/#interactive-mode) keeps cores and memory free for whoever is at the keyboard.

## How machines join and talk

- **Approval.** A machine running the installer shows a short code; it joins only once someone approves that code on the coordinator's dashboard or with `takt approve <code>`. `takt join <host>` and a line from `takt join-command` carry a one-time token instead, which expires after a day unused.
- **Tunnels.** For `takt join --tunnel`, the coordinator puts a key of its own on the host, allowed only to listen on the host's `127.0.0.1:7743`: no shell, no pty. `takt remove` takes it back out.
- **A pinned key.** The installer and every worker connection trust the coordinator's TLS key, pinned at join time, not its name or address. A machine on your network can't pretend to be your coordinator.
- **Outbound only.** Workers dial out to the coordinator and open no ports. Takt uses no SSH.
- **Revocation.** `takt remove <machine>` revokes its token at once, and the worker uninstalls itself when it next connects.
- **The CLI and MCP** reach the coordinator through a local socket on its machine, and with the worker's token from other joined machines.

## Secrets

Secrets are sealed to the one worker that runs the job; the coordinator only relays ciphertext and deletes it when the job ends. See [Keep secrets](/secrets/).

## Updates

Workers update themselves to the coordinator's build, fetched over the pinned connection; a worker never installs a build its coordinator didn't serve. Deploying a build from source with `script/deploy-local` first runs canary jobs with it on every kind of machine in the fleet, and makes it live only when they pass.
