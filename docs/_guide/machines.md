---
layout: default
title: Machines
nav_order: 4
description: Join a machine with one line, reach it over the LAN or Tailscale, remove it, and let Takt put it to sleep and wake it.
---

# Machines

Every machine in the fleet runs a Takt worker. The worker dials out to the coordinator and keeps one connection open: jobs, code, logs and images all travel over it. Takt uses no SSH, and workers open no ports.

The coordinator's own machine runs jobs too, as `local`: it is in the fleet as soon as the coordinator runs. Takt prefers other machines when they have as much room.

## Join a machine

On the coordinator, print a join line:

```sh
takt join-command
```

It prints one line like this, with a fresh token:

```sh
curl -fsSk --pinnedpubkey 'sha256//…' https://chalk.local:7743/install | sh -s -- --token tkj_…
```

Run that line on the machine you want to add. You can paste it in a terminal there, or run it over plain ssh: `ssh flow.local '<line>'`. The installer:

- downloads the matching `takt` binary from the coordinator into `~/.local/bin`,
- installs Tart on a Mac,
- installs the worker as a service and joins.

The download is pinned to the coordinator's key, so the line only works against your coordinator. Running it twice changes nothing. A token that nobody uses expires after a day.

Linux and macOS machines can join. A Linux worker needs Docker with Compose and buildx that its user can use (on Debian or Ubuntu, `sudo apt install docker.io docker-compose-v2 docker-buildx` and `sudo usermod -aG docker $USER`). Install it before joining: the worker runs as a service that keeps running after you log out, so a group added later only reaches it after a reboot. `takt machines` says what is missing and the command that fixes it.

## Remove a machine

```sh
takt remove flow
```

This revokes the machine's token and cancels its running jobs. The worker uninstalls itself the next time it connects.

## Networks

The worker's connection is TLS, trusted by the coordinator's pinned key rather than its name or address. Any route works: the LAN, Tailscale, or both. The join line carries every address the coordinator answers at (its `.local` name when it announces one over mDNS, its LAN addresses, and its Tailscale name and address when Tailscale is up), and the worker tries them in order. A Linux server without mDNS (Ubuntu Server has no avahi) can't be reached by its `.local` name, so its join line names its LAN address instead. `TAKT_LINK_HOSTS` on the coordinator overrides that list.

The coordinator listens for workers on port 7743. Open it in the coordinator's firewall for every network its workers use.

## Run jobs from any machine

Once a machine has joined, `takt run`, `takt status`, `takt wait`, `takt logs`, `takt cancel` and the MCP server work there too. They reach the coordinator over the same port, with the worker's token and pinned key, so there is nothing more to set up. `takt run` ships the checkout on that machine, and `--here` runs on that machine's own worker, in its checkout. Adding and removing machines and draining stay on the coordinator.

## Machine states

`takt machines`, `takt status` and the dashboard show each machine as one of:

- **ready**: takes jobs.
- **getting ready** or **needs setup**: something is still downloading (a Mac's VM images), or something needs a fix, shown with the command to run.
- **asleep**: Takt put it to sleep, and can wake it for work.
- **offline** or **waiting for login**: its worker isn't connected. A Mac with FileVault that shut down cleanly waits for someone to log in after a reboot.

A machine that fails two jobs in a row for infrastructure reasons sits out a short cooldown.

## Sleep and wake

```sh
takt sleep flow
takt wake flow
takt machine set flow --auto-sleep on
```

`takt sleep` suspends a machine. `takt wake` sends it a Wake-on-LAN packet and waits up to 3 minutes for its worker to come back. Both are MCP tools too.

With auto-sleep on, a machine goes to sleep after 30 minutes without jobs, when nothing queued could run on it. When a queued job could run on it and no awake machine takes it, or one takes it only by overcommitting its cores, the coordinator wakes it.

Takt reads a machine's power settings and never changes them. When the machine can't be woken over the network, or can't suspend without a password, `takt sleep` refuses and prints the commands that fix it. Takt never sleeps the coordinator's machine or a machine that is running jobs.

Wake-on-LAN packets don't cross routers or Tailscale. Another awake machine on the sleeping machine's network sends the packet for the coordinator.

## Macs

A Mac runs `takt worker` and Tart, nothing else. Each macOS job runs in a fresh Tart VM that is deleted afterwards: the base image for most jobs, and an image with Xcode for jobs that need `xcode` or `ios-simulator`. A Mac runs at most two macOS VMs at a time, as Apple's licence allows. Linux container jobs run on the Mac too, in one Linux VM that starts on demand and stops after 15 minutes without jobs.

A Mac downloads its VM images by itself after joining. It shows as getting ready until the images it needs are in.

## Windows

Windows machines can't run jobs yet. Jobs that ask for `windows` are refused. Cross-compile Windows builds in a Linux image instead (for example with `cargo-xwin`).
