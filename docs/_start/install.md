---
layout: default
title: Install Takt
nav_order: 2
redirect_from:
  - /install-and-quickstart/
description: Install Takt on each machine; the first starts your fleet, the next ones find it and join once you approve them.
---

# Install Takt

## Quickstart

1. On Linux, install Docker and add yourself to its group (see [Linux notes](#linux-notes)). A Mac or a Windows machine needs nothing first.

2. Run the installer and answer its questions. The defaults are fine.

   {% capture box %}{% include takt/install_box.html class="tk-install-platforms" %}{% endcapture %}{{ box | strip_newlines }}

   Before it asks for an administrator, it lists what it will set up. `--dry-run` prints that plan and changes nothing.

3. Watch the first job. The installer runs one on this machine and says where it ran: `First job ran here in 1.4s.`

4. Check that this machine is ready:

   ```sh
   takt status
   ```

   You should see it listed, marked `(coordinator)`.

5. Start a new Claude Code or Codex session. Open ones don't know about Takt yet. In Codex, open `/hooks` and trust Takt's hooks; the installer reminds you while they aren't trusted.

To add another machine, run the same installer there, or `takt join <host>` from here. See [Add machines](/add-machines/). Your own first job: [Your first job](/first-job/).

Each project needs an image, a `.devcontainer/` or a `Dockerfile`, for its jobs to run on any of your machines. Your agent adds one when a project has none: see [Project images](/images/).

## Requirements

| | Linux | macOS | Windows |
| :--- | :--- | :--- | :--- |
| Takt itself | x86_64 or arm64 | Apple silicon | Windows 10 or 11, x86_64 or arm64 |
| Container jobs | Docker with buildx; Compose for projects that use it | Takt's Linux VM | WSL 2 (Windows 10 version 2004 or later), installed once by an administrator; off until you turn it on |
| macOS VMs | | Apple silicon, at most two at a time | |
| Windows VMs | x86_64 with KVM, libvirt, QEMU and OVMF; off until you turn it on | | x86_64 with QEMU and the Windows Hypervisor Platform; Windows 11 Home works |
| Native Windows jobs | | | Git for Windows, which Takt installs with winget |
| Install for the whole machine | systemd | `--whole-machine`: Linux container jobs only | an administrator, once |
| Agent sessions protected | systemd with cgroup v2; systemd-oomd recommended | | |
| Disk | | 27 GB for the macOS image, 71 GB with Xcode | |

Building the Windows image needs 60 GB free on the machine that builds it, and a project's own Windows image 40 GB. An Intel Mac isn't tested. Release trials install Takt on Debian and Fedora, in a fresh macOS VM and in a fresh Windows 11 VM.

## Other ways to install

| Where | Command |
| :--- | :--- |
| Homebrew | `brew install crmne/tap/takt` |
| Arch (AUR) | `yay -S takt-bin` |
| Debian, Ubuntu, Fedora, Alpine | the `.deb`, `.rpm` and `.apk` files on the [releases page](https://github.com/crmne/takt/releases) |
| Windows | the `.msi` files on the [releases page](https://github.com/crmne/takt/releases) |

A package installs the program only. Then `takt setup` starts a fleet on this machine, or the line `takt join-command` prints on the coordinator joins it to yours.

## What the installer asks

1. **For the whole machine?** On Linux and Windows, Takt runs as a service that starts at boot with nobody logged in, so it asks for an administrator once. Before the password it lists what it sets up, including, on a worker, what lets Takt [sleep it and wake it](/sleep-and-wake/#what-setup-changes) (auto-sleep stays off until you turn it on). On Windows that's a User Account Control prompt, which may open behind the window as a flashing shield on the taskbar; if nobody approves it within 5 minutes, the installer stops, changes nothing, and says how to try again. Answer no, or pass `--user`, to install it for you alone. On a Mac it installs for you, since macOS VMs run only from a login.
2. **Join or start?** It looks for a fleet on your network and your tailnet. It offers to join one, to start a new fleet here, or to take a join code.
3. **Approval.** Joining shows a short code, like `K7P-4QX`. Approve it on the coordinator's dashboard, or there with `takt approve K7P-4QX`, after checking it's the code this machine shows. Requests expire after 15 minutes.
4. **This machine.** Its name, whether it runs the fleet's jobs, auto-sleep, and Interactive mode (on by default for laptops).
5. **Your agents.** Whether to teach your coding agents to use Takt (yes by default), when it finds any; with none, `takt skill install` adds the skill later. See [Use Takt with agents](/agents/).

Starting a fleet makes this machine the coordinator. On a whole-machine install, an account of its own, `takt`, runs the services and the jobs; see [Run Takt safely](/safety/#the-takt-account). The dashboard is at `http://127.0.0.1:7742`.

### Without questions

For scripts and agents:

```sh
curl -fsSL https://takt.now/install | sh -s -- --coordinator --yes     # start a fleet here
curl -fsSL https://takt.now/install | sh -s -- --fleet <name> --yes    # join the fleet found here
curl -fsSL https://takt.now/install | sh -s -- --join <code>           # join with a code from takt join-command
```

## Linux notes

Install Docker and git first, then log in again so the group change applies:

```sh
sudo pacman -Syu --needed git docker docker-compose docker-buildx                  # Arch
sudo dnf install git moby-engine docker-compose docker-buildx                      # Fedora
sudo apt update && sudo apt install git docker.io docker-compose docker-buildx     # Debian
sudo apt update && sudo apt install git docker.io docker-compose-v2 docker-buildx  # Ubuntu
sudo systemctl enable --now docker && sudo usermod -aG docker $USER
```

Each line was checked on Arch, Fedora 45, Debian 13 and Ubuntu 26.04. Docker's own packages (`docker-ce` with its compose and buildx plugins) work too.

| Situation | What to know |
| :--- | :--- |
| Fedora | Fedora's Docker package is `moby-engine`. With SELinux on, Takt gives the folders it shares with containers Docker's shared label (the `z` option). |
| No git | Jobs reach a machine as git snapshots, so one without git (Fedora and Arch cloud images) needs setup until it has it; `takt status` shows the command. |
| A firewall on the coordinator | Other machines dial the coordinator on TCP 7743. When firewalld or ufw is on, starting a fleet opens that port, and only it, and the uninstall closes it again. With another firewall, allow TCP 7743 yourself. |
| Ubuntu Server | It doesn't run systemd-oomd. Install it with `sudo apt install systemd-oomd` so jobs stop before agent sessions when memory runs short. |
| Rootless Docker | Jobs run, but the containers a `--here` job starts don't count toward its memory. See [Run Takt safely](/safety/#containers-a---here-job-starts). |
| No systemd | Install with `--user` and start `takt serve` and `takt worker serve` yourself. |
| cgroup v1 | Takt warns that agent sessions' memory guarantees may not apply. |

## macOS notes

| Situation | What to know |
| :--- | :--- |
| `takt` on your PATH | Takt installs to `~/.local/bin`, which a new Mac's shells don't look in. The installer and the join line add it to your login shell's PATH (`~/.zprofile` for zsh, the Mac's default) and print the `export PATH=...` line for the window you are in; new Terminal windows find `takt`. For a shell Takt doesn't know, it says which folder to add. `takt uninstall` takes the line out again. |
| Apple's Command Line Tools | Jobs get their code with git, which a Mac has once the Command Line Tools are in. The installer and the join line install them before the worker starts, with one sudo prompt. Without a terminal to ask on (a join line over plain SSH), the line says to run `xcode-select --install` at the Mac's screen, or `sudo takt system command-line-tools` in a terminal there; the Mac takes jobs once they are in. |
| Local network | Once Takt's services start, macOS asks whether "takt" may find devices on local networks, with Don't Allow selected. Answer Allow: without it this Mac can't find or reach your fleet. To change it later, use System Settings > Privacy & Security > Local Network; `takt doctor` says when it's off. |
| Running in the background | macOS notes that "takt" can run in the background. That is Takt's coordinator and worker, which start at your login; System Settings > General > Login Items & Extensions lists them. |
| Downloads | The worker downloads VM images in the background: the Linux VM (about 3 GB) for container jobs, a macOS VM (about 27 GB) for macOS jobs, then one with Xcode (about 71 GB). Jobs that need one wait until it's in, and `takt status` shows the progress. `takt machine set <name> --macos off` skips the macOS ones. |
| A Mac that is itself a VM | Every job on a Mac runs in a VM, so a macOS VM whose host gives it no nested virtualization runs only `--here` jobs: Takt checks whether macOS can start VMs there, downloads no images if it can't, and its card says why. A job that only such machines could take is refused when you send it, with the way out (`--here`, or a machine that can run it), instead of waiting. When the Linux VM doesn't start in time, the job's error names its log, `~/Library/Logs/takt-linux-vm.log`. |

## Windows notes

| Situation | What to know |
| :--- | :--- |
| What it asks | Before the User Account Control prompt, the installer lists everything its administrator step does: the `takt` account and services, the firewall rules (TCP 7743 and UDP 5353), Git for Windows, QEMU, WSL 2 and the Virtual Machine Platform, the wake settings, and a restart of Windows when those need one. What it can't install there, such as QEMU on a Windows without winget, it names with where to get it. The installer looks for a fleet through Windows' own network discovery, so Windows Firewall doesn't ask about `takt.exe`. If it ever does, allow it on private networks only. |
| Git for Windows | Jobs get their code with it. Setup installs it for the whole machine with `winget install --id Git.Git -e --scope machine --source winget`, before Takt's services start. Windows gives a service the PATH it had at boot, so Takt looks for git in the PATH Windows has now and in `%ProgramFiles%\Git\cmd` too: Git installed later works without a restart. When that fails, the summary says Takt isn't ready and gives that command to run in PowerShell as administrator; `takt doctor` and `takt status` give it too. |
| QEMU | It runs Windows VMs. Setup installs it with winget (Scoop, for you alone). With neither, as on a fresh Windows that has no winget yet, setup says so and leaves it out: install QEMU for Windows from <https://qemu.weilnetz.de/w64/>. |
| Restart | WSL 2 and the Windows Hypervisor Platform work after one restart of Windows. The summary says so when one is due; until then `takt status` and `takt doctor` say what waits for it, and the worker checks again after it. When WSL's own installer can't install WSL, setup turns its Windows features on and installs WSL with winget. Only when that fails too does the summary add one step for after the restart: run `wsl --update` in PowerShell as administrator, which Takt can't do for you. |
| Firewall | A coordinator on Windows opens TCP 7743, and UDP 5353 so your other machines' installers find it, on private networks only. On a network Windows calls Public (its default for a new network), your other machines can't reach the coordinator: the installer says how to make it private, or to allow the ports there too, and its summary's Next steps say it again. |
| A first job | Takt runs as its own account, which can't act as you in your folders, so `--here` jobs don't run there. `takt run -- echo hello` from your home folder runs in a folder of Takt's own; a project's jobs need a git repository, and an image or `--feature windows`. To run `--here` jobs, install Takt for you alone instead: `takt uninstall`, then in PowerShell `$env:TAKT_USER=1; irm https://takt.now/install.ps1 \| iex`. The refusal says the same. |
| Wake-on-LAN | Where no network adapter can wake the machine (a VM, Wi-Fi only), setup says so, and Takt won't put it to sleep when idle. |

## Update Takt

Update the coordinator's machine. The workers follow it.

On the coordinator's machine, run the installer again. On a whole-machine Linux install, upgrading the `.deb`, `.rpm`, Arch or Alpine package does the same. Takt updates where its services run, restarts them, and keeps their settings:

```text
Updated Takt 0.1.0 → 0.1.1 on build-box. Workers on other machines follow within a minute.
```

Running jobs keep running and reconnect. Any still away after two minutes go back to the queue. Each worker checks the coordinator's version every minute and moves to the coordinator's build. A machine that is only a worker follows its coordinator, so update the coordinator, not the worker.

How a worker moves to the coordinator's build depends on how Takt got onto it:

| Installed with | The worker updates by |
| --- | --- |
| apt, dnf or pacman, from `pkgs.plenty.is` | Asking that package manager for the coordinator's exact version: `apt-get install takt=<version>`, `dnf install takt-<version>`, or `pacman -S takt` when pacman's copy of the repository has that version. A whole-machine install's worker asks root through its service; a worker that runs as you can't, and says what to run. |
| Homebrew (Mac) | `brew upgrade takt`, when Homebrew offers the coordinator's version. |
| The AUR's `takt-bin` | Nothing: your AUR helper updates it. |
| Nothing else (a Mac without Homebrew, Windows) | Replacing itself with the coordinator's build. A release's build comes from its GitHub release and is checked against the release's signed checksums first. A machine on a release never moves to a pre-release on its own. |

Takt never writes over a file a package manager owns. When a worker can't update (the repository doesn't have that version yet, pre-releases never go into the package repositories, or nothing on the machine may run the package manager), it stays on its build, tries again within the hour, and `takt status`, `takt doctor` and the worker's log say why, with the command that updates it when there is one.

`takt doctor` also warns when an older `takt` comes before the package's `/usr/bin/takt` on your `PATH`.

## Uninstall

```sh
takt uninstall
```

It removes Takt's services, folders and programs (a `takt` in your `~/.local/bin` too, and on Windows the installer's own copy in `%LOCALAPPDATA%\takt\bin`), your Takt settings, and the agent skills and MCP servers it added. On a worker it tells the coordinator to forget the machine. For a whole-machine install it asks before removing the `takt` account; on Windows it removes it unless you pass `--keep-account`, and asks for an administrator once, in one User Account Control prompt, as the installer does (none when you are one already). Windows features setup turned on, Git for Windows and QEMU stay, as other programs may use them.

`takt remove <machine>` on the coordinator forgets a machine and uninstalls its worker when it next connects.

<script src="{{ '/assets/js/takt-tabs.js' | relative_url }}" defer></script>
