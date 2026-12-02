---
layout: default
title: Overview
nav_order: 1
redirect_from:
  - /why-takt/
  - /why-not-ssh/
description: What Takt is, the problem it solves for coding agents, and where to go next.
---

# Overview

Takt is a job scheduler for coding agents, running on the computers you already have.

You ask Claude Code or Codex for a feature. It starts subagents, and each runs a build or a test suite at the same moment, on the machine you're sitting at. Memory runs out, the CPU is pinned, and the OOM killer takes a test run, an agent or your desktop. Meanwhile your Mac mini, gaming PC, home server or rented VPS sits idle.

Takt sits between your agents and your machines. Agents type `takt run` where they'd have typed the command. Takt queues the job, runs it in a container or a VM on whichever machine has room, keeps the computer you're using snappy, and hands the result back. On one five-machine fleet with a simple local queue, over nine days, **51% of all machine-hours went to runs that failed**; Takt's fail-fast groups, supersede keys and retries go after exactly that waste.

## Where to go

| You want to | Read |
| :--- | :--- |
| Know how it fits together, and which setups work | [How Takt works](/how-it-works/) |
| Install it and start a fleet | [Install Takt](/install/) |
| Run something through it now | [Your first job](/first-job/) |
| Add your Mac mini, a home server or a VPS | [Add machines](/add-machines/) |
| Hook up Claude Code, Codex or another agent | [Run jobs from agents](/agents/) |
| Test on Windows or macOS without touching your own | [Run Windows and macOS jobs](/windows-and-macos/) |
| Give jobs API keys without leaking them | [Keep secrets](/secrets/) |
| Save power, or keep using a machine while it works | [Sleep and wake machines](/sleep-and-wake/) |
| Know what a job can and can't touch | [Run Takt safely](/safety/) |
| Understand the scheduler | [How scheduling works](/scheduling/) |

## Why not just SSH?

One agent with SSH can run a command on another machine. Ten agents with SSH can't share one: two check `uptime`, both see an idle box, and both start a 14 GB test suite on it. Takt uses no SSH at all: each machine runs a worker that dials out to the coordinator and keeps one connection open.

## The name

*Takt* is German for the beat in music, and in manufacturing **takt time** is the pace a production line keeps to meet demand. Takt keeps your agents' work flowing at the pace your machines can sustain.
