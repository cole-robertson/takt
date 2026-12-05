---
layout: default
title: When something goes wrong
nav_order: 5
description: The usual problems with Takt, one per heading, each with the command that finds the cause and the fix.
---

# When something goes wrong

Start with `takt doctor`. It checks this machine, its coding agents and the project you run it in, and gives the command that fixes each problem. It only reads, and exits 1 when it finds one. `takt status` lists every machine, what each still needs, and why each queued job waits.

## A job stays queued

`takt status` says why each job waits. `takt capabilities` says which machines could run it and what the others lack, with the command or setting that would change it.

## My other machines sit idle

The project has no image, so its jobs run only on the machine that sent them. Ask your agent to add a devcontainer. See [Project images](/images/).

## Agents don't use Takt

Start a new agent session: sessions that were open during the install don't have Takt's skill. If a new session still doesn't, `takt skill status` says what's missing or outdated, and `takt skill install` fixes it.

## Codex ignores the hook

Codex runs a hook only once you trust it. Open `/hooks` in Codex and trust `takt hook pre-tool` and `takt hook session-start`, then check with `takt skill status`. See [Trusting the hook in Codex](/agents/#trusting-the-hook-in-codex).

## A machine says "needs setup"

`takt status` and the dashboard show what it lacks and the command that fixes it. On Linux it's usually Docker: install it with buildx, as in [Linux notes](/installing/#linux-notes). A machine without git (Fedora and Arch cloud images have none, a new Mac has only Apple's placeholder) takes no job that ships code until git is installed; it picks it up within a minute, without a restart.

## A machine won't wake

Wake-on-LAN must be on in its firmware and its network settings. A whole-machine install turns on the network settings itself; the firmware's are yours, and the dashed Auto-sleep button on the dashboard says what is still off. Packets don't cross routers, so an awake machine of the fleet must be on the same network. Cloud VMs can't be woken. See [Sleep and wake machines](/sleep-and-wake/).

## A machine can't reach the coordinator

Other machines dial the coordinator on TCP 7743, so a firewall on the coordinator's machine can keep them out. Starting a fleet opens the port when firewalld or ufw is on; a firewall turned on later, or another one, needs it opened by hand:

```sh
sudo firewall-cmd --permanent --add-port=7743/tcp && sudo firewall-cmd --reload   # firewalld
sudo ufw allow 7743/tcp                                                            # ufw
```

## Takt says this session isn't in its group

Takt's people are in its group, `takt`, and a session gets a new group only when it starts. Right after installing or joining, log out and back in, or run `newgrp takt` in that terminal.

## A Mac can't reach the fleet

macOS may keep apps off the local network until you allow them. The installer and `takt doctor` say so when it happens: allow `takt` in System Settings > Privacy & Security > Local Network.

## "The coordinator doesn't answer, so this job runs here"

The coordinator's machine is off, asleep or out of reach. `takt run` then runs the job on this machine, under the same memory cap, so the work still gets done, and names the coordinator it tried (`takt -v run` adds the details). Turn the coordinator's machine on, or check the network between the two.

## A job was stopped at its memory cap

Takt runs it again once with 1.5 times the memory, and remembers the size for next time. If that isn't enough, ask for more with `--mem`.

## The coordinator runs another version

Workers move to the coordinator's build within a minute. When the CLI on a machine differs, update the coordinator: see [Update Takt](/installing/#update-takt). A worker that can't update, because its package repository doesn't have that version yet or it can't run the package manager, says why under its machine in `takt status` and `takt doctor`, with the command that updates it.

## A disk fills up

Takt removes what it keeps on its own schedule and leaves 15% of each disk free. See [What Takt keeps on a machine](/add-machines/#what-takt-keeps-on-a-machine). `TAKT_CACHE_DIR` moves the cache to a bigger disk.

## Still stuck

Open an [issue on GitHub](https://github.com/crmne/takt/issues) with `takt version` and the output of `takt doctor` and `takt status`.
