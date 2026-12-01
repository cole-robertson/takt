---
layout: default
title: Machines
nav_order: 4
description: Join a machine with one line, reach it over the LAN or Tailscale, remove it, and let Takt put it to sleep and wake it.
---

# Machines

Every machine in the fleet runs a Takt worker. The worker dials out to the coordinator and keeps one connection open: jobs, code, logs and images all travel over it. Takt uses no SSH, and workers open no ports.

The coordinator's own machine runs jobs too: `takt setup` joins its worker over loopback, under the machine's name, and `takt status` marks it `(coordinator)`. Takt prefers other machines when they have as much room, and `--here` jobs submitted on it run there.

## Join a machine

On the coordinator, print a join line:

```sh
takt join-command
```

It prints one line like this, with a fresh token:

```sh
curl -fsSk --pinnedpubkey 'sha256//…' https://workstation.local:7743/install | sh -s -- --token tkj_…
```

Run that line on the machine you want to add. You can paste it in a terminal there, or run it over ssh: `ssh -t gpubox.local '<line>'`. The installer:

- asks for an administrator once (sudo; none as root),
- downloads the matching `takt` binary from the coordinator,
- installs Tart on a Mac,
- installs the worker as a machine-level service that starts at boot with no one logged in, as the account `takt`, and joins (see [Services](#services)).

With `--user` at the end of the line it installs for the machine's user alone, with no administrator, into `~/.local/bin`, as a user service.

The download is pinned to the coordinator's key, so the line only works against your coordinator. Running it twice changes nothing. A token that nobody uses expires after a day. Add `--name <name>` at the end of the line to choose the machine's name.

To try a new machine before it takes the fleet's jobs (a cloud VM, say), print the line with `takt join-command --not-used`. The machine joins with Run jobs here off, set in the same step that first records it, so no queued job lands there first. Test it with `takt run --machine <name> -- <command>` from the coordinator's machine, then turn Run jobs here on (`takt machine set <name> --jobs on`, or its ⋯ menu).

Linux and macOS machines can join. A Linux worker needs Docker with Compose and buildx that its user can use:

```sh
sudo pacman -S --needed docker docker-compose docker-buildx          # Arch
sudo dnf install moby-engine docker-compose docker-buildx             # Fedora
sudo apt install docker.io docker-compose-v2 docker-buildx            # Debian, Ubuntu
sudo systemctl enable --now docker && sudo usermod -aG docker $USER
```

Install it before joining, and the installer puts the `takt` account in the `docker` group. Added later, `sudo usermod -aG docker takt && sudo systemctl restart takt-worker` does it. `takt machines` says what is missing and the command that fixes it.

Joining a Linux machine also writes the systemd user slices its jobs run in (`takt.slice`, `takt-agents.slice` and `takt-jobs.slice`, see [protecting agent sessions](#protecting-agent-sessions)); nothing needs setting up by hand. A Windows machine joins with the PowerShell line `takt join-command` also prints, and runs Windows jobs natively (see [Windows](#windows)).

## Services

A machine-level install (the default) runs Takt's services as an unprivileged account of their own, `takt`, from the OS's service manager:

- Linux: system units `takt.service` (the coordinator) and `takt-worker.service`, in `takt.slice`. The `takt` account lingers, so its user manager runs from boot and holds the jobs' scopes (`takt-jobs.slice`) and libvirt's session (`qemu:///session`) for Windows VMs. Docker's containers run in `takt-containers.slice`. Logs: `journalctl -u takt-worker`.
- macOS (with `--whole-machine`; a Mac installs per user by default, see [Macs](#macs)): LaunchDaemons `now.takt.coordinator` and `now.takt.worker` running as a hidden account `takt`, for Linux container jobs only.
- Windows: services `takt-coordinator` and `takt-worker`, started automatically at boot by the service control manager, running as a local account `takt` that isn't an administrator (a local account, not a virtual one, since WSL's distros belong to a user with a profile). Its files are in `%ProgramData%\takt`; you may read its programs and the worker's config, and reach the coordinator's socket, and nothing else there. Installing takes one UAC prompt: the join line asks for it, and `takt setup` prints the line to run in an elevated PowerShell. `takt.exe` itself still registers nothing. A `--here` job is refused on a Windows system install, since a service account can't act as you; `--user` keeps the per-user Scheduled Tasks for that.

The account owns Takt's state, caches and programs, and runs the jobs: container jobs run as its uid, and a `--here` job runs as the person whose checkout it works in. The people the install names (`sudo takt system add-user <name>` adds one) reach the coordinator's socket, read the worker's config, deploy builds and restart the services. A machine removed with `takt remove` keeps its services installed but stopped; `sudo takt uninstall` removes them.

The `takt` account is in the `docker` group, which on Linux is as good as root on that machine; it is what running containers takes.

## Protecting agent sessions

On Linux, Takt keeps jobs from taking the memory your agent sessions need with three systemd user slices, which `takt setup`, joining, `takt protect` and `takt agent` write to `~/.config/systemd/user` (or `$XDG_CONFIG_HOME/systemd/user`) and start:

- `takt.slice`, the parent, capped at about 90% of the machine's memory so the desktop stays usable;
- `takt-agents.slice`, where `takt protect --self` and `takt agent` put agent sessions, with a `MemoryLow` guarantee (a quarter of the memory, at most 16 GB) the kernel reclaims around;
- `takt-jobs.slice`, where every job runs, which systemd-oomd stops first under memory pressure.

What each machine applies depends on its distribution, and Takt says what is missing with the command that fixes it:

- `MemoryLow`, `CPUWeight` and `IOWeight` need the memory, cpu and io cgroup controllers delegated to your user. Current Arch, Fedora, Debian and Ubuntu do; on an older systemd, `takt setup` prints the drop-in that delegates them.
- Stopping jobs under memory pressure needs systemd-oomd running. Fedora and Ubuntu's desktop run it out of the box (Ubuntu Server and cloud images don't: `sudo apt install systemd-oomd` there); on Arch, `sudo systemctl enable --now systemd-oomd`; on Debian, `sudo apt install systemd-oomd` first. Without it the `MemoryLow` guarantee still shields sessions.
- Without a systemd user manager at all (a container, or a distribution without systemd), jobs still run with their memory caps, and Takt reserves headroom for sessions when it places jobs.

macOS and Windows have no slices: Takt reserves memory for running agent sessions when it places jobs, and jobs run in VMs (macOS) or Job Objects (Windows) with their own memory caps.

## Remove a machine

```sh
takt remove gpubox
```

This revokes the machine's token and cancels its running jobs. A per-user worker uninstalls itself the next time it connects: its service, Takt's slices, its files and caches, and the containers, images and volumes Takt made in Docker. The base images Takt's builds pulled and Docker's build cache stay, as other projects may use them; `docker image prune -a` and `docker builder prune` remove what nothing uses. On a Mac, Tart and its images in `~/.tart` stay; `takt remove` says so with the command. A machine-level worker forgets the coordinator and stays stopped until it joins again, since removing services is an administrator's (`sudo takt uninstall`).

## Networks

The worker's connection is TLS, trusted by the coordinator's pinned key rather than its name or address. Any route works: the LAN, Tailscale, or both. The join line carries every address the coordinator answers at (its `.local` name when it announces one over mDNS, its LAN addresses, and its Tailscale name and address when Tailscale is up), and the worker tries them in order. A Linux server without mDNS (Ubuntu Server has no avahi) can't be reached by its `.local` name, so its join line names its LAN address instead. `TAKT_LINK_HOSTS` on the coordinator overrides that list. For a machine that reaches the coordinator another way (an SSH tunnel, a tailnet address the coordinator doesn't list), `takt join-command --host <address>` puts that address first in the line, with the link port unless you give one.

The coordinator listens for workers on port 7743. Open it in the coordinator's firewall for every network its workers use.

## Run jobs from any machine

Once a machine has joined, `takt run`, `takt status`, `takt wait`, `takt logs`, `takt cancel` and the MCP server work there too. They reach the coordinator over the same port, with the worker's token and pinned key, so there is nothing more to set up. `takt run` ships the checkout on that machine, and `--here` runs on that machine's own worker, in its checkout. Adding and removing machines and draining stay on the coordinator.

## Machine states

`takt status` and the dashboard show each machine as one of:

- **ready**: takes jobs.
- **getting ready** or **needs setup**: something is still downloading (a Mac's VM images), or something needs a fix, shown with the command to run. What only some jobs need is a note instead, and the machine stays ready for the rest: a Mac's Xcode image downloading, or a KVM host building its Windows image.
- **asleep**: Takt put it to sleep, and can wake it for work.
- **stopped since**: someone stopped using it. It runs nothing until someone uses it again.
- **offline**, **waiting for disk unlock** or **waiting for login**: its worker isn't connected. A Mac with FileVault that shut down cleanly waits after a reboot: for its disk to be unlocked at its screen when Takt runs for the whole machine, or for someone to log in with a per-user install.

A machine that fails two jobs in a row for infrastructure reasons sits out a short cooldown.

## Sleep and wake

```sh
takt sleep gpubox
takt wake gpubox
takt machine set gpubox --auto-sleep on
```

`takt sleep` suspends a machine. `takt wake` sends it a Wake-on-LAN packet and waits up to 3 minutes for its worker to come back. Both are MCP tools too.

The dashboard shows a Sleep and Auto box on each machine Takt can sleep and wake: Sleep puts it to sleep now, and Auto is the auto-sleep toggle, filled when it is on, an outline when it is off. On an asleep machine Wake takes Sleep's place. On a machine Takt can't sleep, it shows "Can't auto-sleep". Click it for a card with the reason and the exact fix, ready to copy; once the fix is in, Check again reads the machine's power settings at once (`takt machine check <machine>` does the same). A joined machine can change its own auto-sleep; the coordinator's machine can change any machine's.

With auto-sleep on, a machine goes to sleep after 30 minutes without jobs, when nothing queued could run on it. When a queued job could run on it and no awake machine takes it, or one takes it only by overcommitting its cores, the coordinator wakes it.

Takt reads a machine's power settings and never changes them. It reads them again at least every 2 minutes, so a fix shows without restarting anything. When the machine can't be woken over the network, or can't suspend without a password, `takt sleep` refuses and prints the commands that fix it. Takt never sleeps the coordinator's machine or a machine that is running jobs.

Wake-on-LAN packets don't cross routers or Tailscale. Another awake machine on the sleeping machine's network sends the packet for the coordinator. A virtual machine (a cloud VM) can't be woken by Wake-on-LAN, so Takt doesn't sleep it and offers no fixes for it, and it never takes a public address for a broadcast address.

## Interactive mode

```sh
takt machine set laptop --interactive on
```

Interactive: someone is using this machine; Takt keeps 2 cores and 4 GB free and runs jobs at the lowest priority. Takt still uses the machine, but keeps it responsive. Turn it on before you play a game or edit a video on the machine, and off again when you leave, so jobs have all of it. In detail, it keeps 2 of the machine's cores (1 on a machine with 4 cores or fewer) and 4 GB of memory unbooked for the person, and keeps 4 GB really free; it overcommits the cores only while measured CPU stays under the share it may book (75% on an 8-core machine, at most 85% as on any machine). Jobs there run at the lowest CPU and IO priority.

It takes effect at once, for the jobs already running too. The scheduler books the new headroom from its next placement, and the coordinator tells the machine's worker, which on Linux sets the CPU and IO weights of the slices every job there runs in:

- `takt-jobs.slice` (jobs in place and Windows VMs) goes to a weight of 1 in Interactive mode and back to 50 out of it;
- `takt-containers.slice` (container jobs and their sidecars, once the one-time setup below made it) goes to 1 and back to 100, systemd's default, level with the desktop session as Docker's own containers are.

Each job keeps its own weight by its cores and priority inside its slice, so turning Interactive mode off gives jobs that started in it their full share back. A job in place started in Interactive mode also runs at nice 19, and turning Interactive mode on renices the processes of the jobs already running to 19. Turning it off can't renice them back: lowering nice needs a privilege most users don't have, and inside its own scope nice only weighs a job's processes against each other. The worker remembers the mode it last applied and applies it again when it starts, as the runtime weights are gone after a reboot; the coordinator sends it again whenever the worker connects. A worker that isn't connected gets it when it is back; until then the dashboard shows the toggle dashed.

It is on by default for laptops (a machine with a battery, or a MacBook) and off for the rest, until someone sets it. The dashboard has an Interactive toggle on each machine, and `takt status` marks the machines in Interactive mode with `interactive`. A joined machine can change its own; the coordinator's machine can change any machine's. On macOS, Interactive mode keeps its cores and memory free, and jobs there run in VMs.

### Containers in Interactive mode

Docker starts containers under `system.slice`, outside your user's slices and level with your desktop session, so a container job's own weight only ranks it against other containers. To make container jobs yield too, run this once on each Linux machine, as root (`takt status`, the dashboard and the worker's log print it with the path of your `takt`):

```sh
sudo takt machine setup-interactive --user $USER
```

It writes `/etc/systemd/system/takt-containers.slice`, a system slice Takt starts its job containers and their sidecars in (`docker --cgroup-parent`), and `/etc/polkit-1/rules.d/50-takt-containers.rules`, a polkit rule that lets that user change the slice's properties (`systemctl set-property takt-containers.slice`, the `set-property` verb of `org.freedesktop.systemd1.manage-units`, for that one unit and nothing else) without a password. It needs only systemd and polkit, so it is the same on Arch, Fedora, Debian and Ubuntu. Containers started before it ran stay where they are; the next ones start in the slice.

It works with Docker's systemd cgroup driver, the default on current distributions. With the cgroupfs driver, or rootless Docker, containers stay in Docker's own cgroup: `takt status` notes it, and jobs in place and VMs still yield. Until the setup runs, a container job in Interactive mode still gets Docker's lowest weights, against other containers only. Docker's image builds run inside the Docker daemon itself, so they don't yield either way.

A machine nobody sits at, a virtual machine or a Linux server with no display connected and nobody logged in at its own keyboard, gets none of this mode's setup advice.

## Use

```sh
takt machine set laptop --jobs off
takt machine set laptop --jobs on
```

Turn **Run jobs here** off in the machine's ⋯ menu on the dashboard (or run `takt machine set <machine> --jobs off`) for a machine you want to yourself for a while: a laptop you take on the road, a Mac you need for a demo. It takes effect at once. Takt stops every job running there, for real (its container, VM or process), and puts each back in the queue as if just submitted: the same job id, priority and sizing, and it counts as neither a failure nor a retry. Its log says "takt: laptop was stopped, so this job went back to the queue", then shows the new run. Another machine with room runs it.

Takt runs nothing on a stopped machine, and doesn't put it to sleep or wake it, for queued work or anything else. It stays joined and its stats keep showing; `takt status` says "stopped since 14:05", and the dashboard shows "not used" on its row. Turning Run jobs here back on (or `takt machine set <machine> --jobs on`) lets Takt run jobs there again.

On a joined machine, `takt machine set --jobs off|on` with no machine name acts on that machine. A joined machine can stop only itself; the coordinator's machine can stop any machine, including itself. On the dashboard, each machine's row keeps only the everyday toggles, Auto-sleep and Interactive; its ⋯ button opens its menu under the row, with Run jobs here and [what it runs](#what-a-machine-runs). Escape or a click outside closes it.

A queued job that only stopped machines could run, such as a `--here` job or one needing a feature only that machine has, says so, for example "waits for build-mac to be used again", and runs once someone uses it again. A stop lasts until someone uses the machine again, through restarts of the coordinator and the machine.

## What a machine runs

Every machine runs container jobs. What else it runs is a setting of its own, in its ⋯ menu on the dashboard or with `takt machine set`:

| Setting | Flag | Where | Default |
|---|---|---|---|
| Windows VMs | `--windows on\|off` | x86_64: Linux with KVM, or Windows with QEMU and the Windows Hypervisor Platform | off |
| macOS VMs | `--macos on\|off` | a Mac with Apple silicon | on |
| Linux VM for containers | `--linux-vm on\|off` | a Mac with Apple silicon; Windows with WSL 2 | on for a Mac, off for Windows |

```sh
takt machine set gpubox --windows on
takt machine set studio --linux-vm off
```

The menu lists only the settings a machine can have. One it can't have yet is greyed, with what is missing and what to do once on the machine, with a Copy button: a Windows machine without the Windows Hypervisor Platform shows "Can't yet: the Windows Hypervisor Platform is off" and its fix (see [Windows VMs on a Windows machine](#windows-vms-on-a-windows-machine)). `takt capabilities` says the same under `windows-vm`. A change is logged on the coordinator with who made it, takes effect at once and lasts through restarts. A joined machine can change its own; the coordinator's machine can change any machine's.

- **Windows VMs off:** the machine never downloads, builds or pulls the Windows image, isn't handed the build, and gets no Windows jobs. Turning them off stops a build or download running there and deletes that machine's Windows image and downloads, without asking: a Windows job's VM still running there finishes first. The coordinator's registry keeps its copy, so turning them on again pulls it in about a minute and a half. With no machine that has them on, a Windows job waits with "needs windows: no machine has Windows VMs on".
- **macOS VMs off:** the Mac takes no macOS jobs and downloads no macOS images. The images it already has stay; delete them with `tart delete` if you need the space.
- **Linux VM off:** the Mac takes no container jobs, and doesn't download the Linux VM's image. A Mac with both off takes no jobs. A Windows machine with it off runs Windows jobs only (see [Linux containers on a Windows machine](#linux-containers-on-a-windows-machine)).

Machines from before these settings keep what they had. Each is decided by its first probe after the update: a machine that has a Windows image gets Windows VMs on, every other machine gets them off (and a download still going there stops, and what it left is deleted). Until then its worker does what it did before and is sent nothing, and a worker deletes its image only when the coordinator tells it Windows VMs are off, never because it hasn't heard yet. Turning Windows VMs on starts the pull from the coordinator's registry (or the build) at once. `TAKT_WINDOWS_VMS=off` in a worker's environment keeps Windows VMs off whatever the setting says; Takt's tests use it.

## GPUs

A job asks for what it does with a GPU, never for a vendor or a machine. Each machine finds its NVIDIA, AMD and Intel cards and offers only the capabilities its jobs can really use:

| Capability | What it means | Offered when |
|---|---|---|
| `cuda` | CUDA on an NVIDIA card | Docker has the NVIDIA runtime and `nvidia-smi` sees the card |
| `nvenc` | NVIDIA's video encoder | as `cuda`, on cards that have one (not the A100 or H100) |
| `vaapi` | VA-API video decode and encode | an AMD or Intel card with a render node, and `vainfo` opens it (or, without `vainfo`, the host has the card's VA-API driver: `radeonsi`, `iHD` or `i965`) |
| `vulkan`, `opengl` | Vulkan and OpenGL | an AMD or Intel card with a render node (Mesa), or an NVIDIA card as for `cuda` |
| `rocm` | ROCm on an AMD card | `/dev/kfd` is there and current ROCm supports the card's gfx target (RDNA 2 and newer, and AMD's Instinct cards; not Polaris or Vega) |
| `metal` | Metal on a Mac | the Mac's macOS VM image is in: the job runs in a macOS VM, which gets Apple's paravirtualized GPU |

`--feature gpu` still works and means `cuda`, with a note on stderr to ask for the capability instead. A devcontainer's `hostRequirements.gpu` also means `cuda`.

A job gets a card only for the capabilities it asked for: `cuda` and `nvenc` through Docker's NVIDIA runtime (`--gpus all`), the others on AMD and Intel as `/dev/dri` (and `/dev/kfd` for `rocm`). The job runs as a normal user, so it joins the groups that own those device files. The image brings the user-space drivers: Mesa's VA-API and Vulkan drivers, or ROCm's runtime.

`--gpu-mem` counts the memory of the cards with the capability the job asked for. An Intel iGPU shares system memory, so it has no GPU memory of its own to reserve.

When no machine offers a capability, the job waits and says so: "needs vaapi: no machine has it". An NVIDIA card whose Docker has no NVIDIA runtime shows a note on its machine with the command that adds it, and a `cuda` job says "needs cuda: gpubox's Docker can't use its GPU yet (see the note on gpubox)".

Metal in a macOS VM is Apple's paravirtualized GPU: Metal works, but it is slower than the Mac's own GPU and lacks some of its features, so check that a Metal-heavy job runs there before relying on it.

## Disk

Everything Takt keeps on a machine can be rebuilt, and Takt removes it again by itself. It keeps:

- **Images**: each project's image, built or pulled from the coordinator's registry, and the small image on top of it that gives the job's user your uid.
- **Caches**: each project's package and build caches (npm, Cargo's registry and one `target` per project, Gradle, pip and the like) in Takt's cache directory, and the volumes a project's image declares.
- **VM images**: a Mac's Tart images, and a KVM host's Windows image.
- **Job checkouts**: each job's checkout of its snapshot, and its record (its log and result), which nothing reads once the job has ended.

Every hour, and before a job when a disk is short of space, the worker removes what has gone unused:

| What | Removed after |
| --- | --- |
| Job checkouts | a day after the job ended (its record a week after), never while it runs |
| Takt images, except each project's newest | 7 days unused, or as soon as their base image is gone |
| Stopped job containers, and volumes no job uses any more | at once |
| Project caches | 14 days unused |
| VM images the machine's settings no longer need | 30 days unused |

Takt keeps at least 15% of each disk it writes to free (its cache directory's and Docker's), and what it could remove (job checkouts, project caches, its images and volumes, VM images no longer needed) to at most 25% of that disk. The image registry, git mirrors and the VM images a machine needs don't count toward the 25%, since removing caches wouldn't shrink them. When a disk is past either line, the worker removes more in the same order, least recently used first, and stops once the disk is back within them. It never touches what a running job uses, anything used in the last 3 hours, or Docker images, containers and volumes that aren't Takt's.

The Linux VM a Mac runs container jobs in, and the WSL 2 distro on Windows, are Takt's own, so everything in their Docker counts as Takt's: its build cache goes first (unused for 7 days on every pass, down to the last 3 hours' under pressure), then images and volumes by the same rules, including the base images builds pulled. The worker runs the VM's pass every hour while the VM runs, at once when its last reading of the VM's disk has less than 15% free, and the VM checks again before each job: short, it tidies first, and with less than 5% or 2 GB free after that it refuses the job, which goes back to the queue. `takt status` and the dashboard show the VM's disk (a row says "Linux VM 3% free" while it is short), with how to give it more room. On a Mac, when the VM's disk is still short after a pass and the Mac keeps 15% free with it, Takt grows the disk by half by itself: once no job runs in the VM, it stops the VM (its container jobs wait meanwhile, and the card says the disk is growing), grows the disk, starts the VM again and grows its filesystem into it, and the event log says "grew the Linux VM's disk on mac-mini from 120 GB to 180 GB". Only when the Mac hasn't the room does the row give the command, with Tart's full path, to run once you've made room. On Windows, `wsl --manage takt-linux --resize <size>` (WSL 2.5 or later) raises the distro's limit.

Docker's build cache is shared by every build on the machine, Takt's and yours, so Takt leaves it alone. Only as a last resort, when a disk still has less than 5% free after all of the above, does it prune build cache unused for 7 days, and the event log says it did. A Mac does the same inside its Linux VM while that runs. A Windows machine has no Docker or VM images to tidy: it removes its job checkouts and project caches by the same rules, under `%LOCALAPPDATA%\takt\cache`. A pass that frees more than 5 GB says so in the dashboard's event log. The coordinator's image registry keeps the newest three images of each project, and only the newest when its disk is short; it also keeps every image a queued or running job needs, and any pushed in the last 30 minutes.

## Macs

A Mac runs `takt worker` and Tart, nothing else. Each macOS job runs in a fresh Tart VM that is deleted afterwards: the base image for most jobs, and an image with Xcode for jobs that need `xcode` or `ios-simulator`. A Mac runs at most two macOS VMs at a time, as Apple's licence allows. Linux container jobs run on the Mac too, in one Linux VM that starts on demand and stops after 15 minutes without jobs. Its clock is checked against the Mac's before each job and set when the Mac slept and it fell behind.

On a Mac, Takt runs per user by default: macOS VMs, the main reason to add a Mac, run only from a logged-in session (Apple's Virtualization framework doesn't run macOS guests from a system service), so the worker is a LaunchAgent that starts at your login, and with FileVault the Mac needs a login after a restart. `--whole-machine` (on the installer, the join line, `takt join` or `takt setup`) runs Takt from boot instead, as LaunchDaemons with an account of their own, `takt`, with no login needed: that Mac runs Linux container jobs only, and its card says why. `sudo takt setup --user` moves a Mac from the whole machine back to you, keeping its worker's key, name, settings, caches and Tart images (moved by rename or an APFS clone, nothing copied), and removes the daemons and the `takt` account.

A Mac downloads its VM images by itself after joining. It shows as getting ready until the images it needs are in. Either kind of VM can be turned off in its ⋯ menu (see [What a machine runs](#what-a-machine-runs)), and a Mac doesn't download the images of the ones that are off.

## Windows

Windows jobs (`--feature windows`, or `runs-on: windows` in `takt.yml`) run on a Windows machine that joined the fleet, or like GitHub's hosted Windows runners: each in a fresh Windows 11 VM that is thrown away afterwards, on a worker of its own. The VMs run on x86_64 machines that have [Windows VMs on](#what-a-machine-runs), at most two at a time on each: Linux machines with KVM, and Windows machines with QEMU on the Windows Hypervisor Platform (see [Windows VMs on a Windows machine](#windows-vms-on-a-windows-machine)). With both, a job goes to a Windows machine that is online and has room without overcommitting its cores, where it starts at once; placement stays by its needs, so when none has room it runs in a VM, and its log says so.

For Windows jobs, declare what they need in `takt.yml` under [`windows`](/takt-yml/#windows-jobs): a `setup` script (`winget install ...`) and `env`. A fresh VM has only Windows, Git and PowerShell, so a job that passes on a Windows machine with Ruby installed fails in a VM with "'bundle' is not recognized" until the project declares it. A project that declares `windows` gets its own image, and its Windows jobs run only in VMs, reproducibly; `--feature windows-native` sends one to a Windows machine instead.

```sh
takt run --name "myapp: windows tests" --feature windows --cores 4 --mem 8G -- cargo test --workspace
```

- **The command** goes to `cmd.exe` as it is (`cmd /c` semantics): `takt run --feature windows -- cargo build` runs `cargo build`, and a command with `&&` or pipes can be one quoted string. PowerShell is there as `powershell`, and Git for Windows' `bash` as on GitHub's runners. Git for Windows' `bin` folder (`bash`, `sh`) is on every Windows job's PATH, on a Windows machine and in a VM; its `usr\bin` is not, so MSYS `perl` and `link` don't shadow the native ones.
- **The checkout** is the job's snapshot, uncommitted changes included, checked out in the VM by Git for Windows. `--artifact` files come back before the VM goes.
- **Secrets and `--env`** reach the job's environment in the VM only. A `PATH` or `HOME` from Linux is left out.
- **Memory:** the VM gets the job's cores (at least 2) and memory (at least 4 GB, what Windows 11 needs). Inside, the job runs in a Windows Job Object capped at its memory; a job that hits the cap runs again once with more, as on Linux.
- **Speed:** a job's VM boots and its worker dials in 14 to 17 seconds after it starts, so a short command takes 16 to 19 seconds in all.

### How a Windows job runs

Each job gets an ephemeral worker, like GitHub's ephemeral runners. The coordinator mints a token good for that one job and asks a KVM host to boot a fresh VM from its Windows image, with a small disc holding the coordinator's Windows build of `takt` and how to reach the coordinator. At boot, the image starts that worker; it dials in over the link (as `win-<job>-r<attempt>`, a name for the link only), and keeps dialing until it gets through. It has 6 minutes to; the time its host is offline doesn't count (the VM reaches the coordinator through the host's network, so a host whose network drops holds its VM back too), up to 15 minutes more. Then the coordinator runs the job there the way it runs any job: it ships the checkout, starts the job, streams its log and collects its artifacts. The job belongs to the host: status, the dashboard, the event log, `takt logs`, history and sizing show it under the host with a "Windows VM" tag, as macOS VM jobs show under their Mac with "macOS VM" and container jobs in a Mac's Linux VM with "Linux VM", and its reservation counts against the host. The VM's worker is never a machine: not in `takt status`, the dashboard or `takt capabilities`, never given other work or settings. However the attempt ends (done, failed, cancelled, retried, sent back to the queue), the host destroys the VM and its disk, and the coordinator forgets its worker. A coordinator restart doesn't: the VM's worker dials in again and the coordinator attaches to the job there, as on any machine. Only a job the restart caught before it started in the VM (still booting), or whose VM's worker isn't back within 3 minutes, is lost: its VM goes and the job goes back to the queue. On start the coordinator destroys every job VM that isn't its job's current attempt; each host's reaper does the same for the VMs of attempts its coordinator no longer runs. So every Windows job runs Takt's own Windows code.

A coordinator without a Windows build in its `bin` directory, or a host whose worker is older, runs the job the earlier way: the host's worker drives the VM over SSH.

### Where the image comes from

The image is Windows 11 Pro, the same Windows Omarchy's Windows VM installs through [dockur/windows](https://github.com/dockur/windows): the ISO from Microsoft's own download servers, installed unattended, with the virtio drivers from Fedora and Git for Windows and OpenSSH from GitHub. It isn't activated, so it runs indefinitely, which suits VMs that live for one job.

It is built once in the fleet. The first KVM host with Windows VMs on to ask the coordinator gets the build; the others show "waiting for gpubox to build the Windows image (34%)" and Windows jobs say "needs windows: gpubox is building its Windows image (34%)". The builder checks that a copy of the image boots and answers, then pushes it, compressed, to the coordinator's registry, and the other hosts pull it from there. If the registry can't hold it without going under its free-space reserve, each host builds its own. Building takes about 10 minutes once Windows is downloaded (Setup about 9, the rest under a minute; the 8.5 GB download takes 10 minutes to an hour depending on the line), sharing under 2 minutes, and a pull about a minute and a half, test boot included. Other jobs run on the machines meanwhile.

A machine with Windows VMs off, one someone stopped using, and a laptop running on its battery neither builds nor downloads the image. A build or download that fails is tried again quietly, after 10 minutes, 30 minutes, 2 hours and then every 6 hours, and shows once in the dashboard's event log, where Retry now starts it again at once. The whole log is in `build.log` next to the image.

The image lives in Takt's cache directory, under `images/windows` (`TAKT_CACHE_DIR` moves it, with the rest of the cache), and a build needs 60 GB free there. Turning Windows VMs off deletes it.

### A project's own Windows image

A project whose `takt.yml` has [`windows`](/takt-yml/#windows-jobs) gets an image of its own on each KVM host, built on the first job that needs it: a VM boots from the base image, runs the project's setup step by step, shuts down, and its disk stays as an overlay of the base image (`images/windows/projects/<key>` in Takt's cache). Each of the project's jobs boots a throwaway overlay on top of it, so a job starts as fast as from the base image. The key is a hash of the setup, the env and the base image, never the project's name, so every worktree and repository with the same setup shares one image, and a new base image means a new project image too.

The job that builds it waits, with "building workstation's Windows image for ruby_llm (setup step 2 of 3)" in its log; its timeout starts after. With more than one KVM host, the builder shares the image through the coordinator's registry, as it does the base image, and the other hosts download it. A setup that fails fails its job with the setup's log and an event, and isn't tried again for a day, until the setup or the base image changes, or a job runs with `--no-cache`. An image unused for 30 days, or made on a replaced base image, goes with the [disk policy](#disk).

### Setting up a KVM host

The worker needs libvirt, QEMU and the OVMF firmware, and the user in the `kvm` group (most distros open `/dev/kvm` to logged-in users already). Until they are in, the machine shows a note with the command, for example on Arch:

```sh
sudo pacman -S --needed libvirt qemu-system-x86 qemu-img edk2-ovmf
```

Takt uses libvirt's per-user session (`qemu:///session`): no system daemon to enable, no `libvirt` group, and no bridge or firewall changes, since jobs only need outbound network through QEMU. No TPM emulator or Secure Boot firmware is needed either: the answer file skips Windows 11's TPM and Secure Boot checks, as dockur's does. Each job's VM is named `takt-winvm-<job>-r<attempt>`; `virsh -c qemu:///session list` shows the running ones, and the worker destroys those of jobs that ended and deletes their disks. Each VM runs in a scope of its own in `takt-jobs.slice` (`takt-vm-<name>.scope`), capped at its memory plus 1 GB, so it never counts as your session even when your own `virsh` started libvirt's daemon.

```sh
takt worker windows-image status       # where the image is and how far a build got
takt worker windows-image build        # build one now, in the foreground
takt worker windows-run -- cmd /c ver  # this checkout in a fresh VM over SSH, without a coordinator
```

### A Windows machine of your own

A Windows 10 or 11 machine (amd64) joins like any other, with no administrator: `takt join-command` prints a PowerShell line next to the sh one, with the same token (`takt join-command --windows` prints only that line). In Git Bash the sh line works too: it hands off to the same PowerShell installer. Run it in PowerShell on the machine, or from cmd or over SSH as `powershell -NoProfile -Command "<line>"`; add `-Name <name>` at its end to choose the machine's name (a laptop that dual-boots joins under another name than its Linux side).

The line fetches the installer from the coordinator over HTTPS, trusting only the coordinator's key. The installer, in PowerShell, installs `takt.exe` and its windowless build `takt-worker.exe` into `%LOCALAPPDATA%\takt\bin` (and on your PATH), joins, and registers the worker as a Scheduled Task of yours: it starts at your logon, runs hidden with your normal rights at below-normal priority, keeps running on battery, and starts again if it fails; it logs to `%LOCALAPPDATA%\takt\state\worker.log`. `takt.exe` itself never writes a program or a scheduled task. Each build lives in `versions\takt-<version>.exe` and the file `current` names the one the worker runs: an update to the coordinator's build adds the new one and points `current` at it, so nothing is ever renamed over a program that runs, and a running job keeps the build it started with. Builds nothing runs any more are deleted; the supervisor's own update takes effect at the next logon. The worker runs above normal priority and its jobs at normal priority, free to set their own threads' priorities, so a heavy build never starves its link to the coordinator; in Interactive mode a job's share of the CPU is weighted low instead, so your apps come first. `takt remove <name>` on the coordinator removes the task, the programs and the PATH entry, through the `uninstall.ps1` the installer put beside them, which also works by hand.

After joining, the installer sets the machine up for its jobs and VMs, as a Mac's installs Tart (`takt setup` does the same on a Windows coordinator). It checks each piece and installs what is missing: Git for Windows for you only (`winget --scope user`), QEMU through Scoop when you have it, then, in one step that needs an administrator, which it explains before Windows asks you once (User Account Control), the Windows Hypervisor Platform feature and QEMU through winget for Windows VMs, WSL 2 (`wsl --install --no-distribution`, with the Virtual Machine Platform) for the Linux VM, and the network adapter's wake-on-LAN settings. It never changes Windows Defender. A machine whose firmware has virtualization off gets no VM pieces, and says how to turn it on. When Windows must restart for what was turned on, it says so; the worker starts at your next logon and checks again, and the machine's card says what is still missing. Its Windows VMs and Linux VM turn on by themselves once it can run them, as a Mac's do. Run again, the installer changes nothing that is in place. `takt uninstall` (or `takt remove` on the coordinator) removes Takt's task, files and Linux VM distro, and leaves the Windows features, Git and QEMU, which other programs may use.

The Windows builds are unsigned unless the coordinator's operator configures signing (`script/sign-windows`, which `script/deploy-local` runs). Windows Defender's behavior detection can quarantine an unsigned `takt.exe` (`Behavior:Win32/Persistence.A!ml`); the machine then goes offline and its jobs run elsewhere.

- **Git for Windows** checks the jobs out. Without it the machine says "needs setup" with the fix, `winget install --id Git.Git -e --scope user`, and takes no jobs until it is there; the worker finds it without a restart.
- **Jobs** run natively as in a VM: a checkout of the job's snapshot, the command under `cmd.exe` in a Job Object capped at the job's memory, cancelled by ending the Job Object, with whatever the machine has installed. A job that reaches its cap is stopped and says so ("the job reached its memory cap 12G"), and runs again with more, as on Linux: past the cap, Windows makes allocations fail rather than stopping the job, and a build then fails in odd places. The machine takes Windows jobs, and container jobs once its [Linux VM](#linux-containers-on-a-windows-machine) is on (a job without `--feature windows` or a container expects a Unix shell), and not those of a project whose `takt.yml` declares [`windows`](/takt-yml/#windows-jobs), which run in VMs from its image, unless a job asks for `--feature windows-native`.
- **Sleep:** the machine stays awake while a job runs (a power request; the display can still turn off). Takt doesn't put Windows machines to sleep or wake them: it shows whether one could be woken (never over Wi-Fi), and only reads those settings.

Windows-only software that needs real hardware attached stays outside Takt.

### Windows VMs on a Windows machine

A Windows machine can run Windows VMs too, Windows 11 Home included: QEMU for Windows on the Windows Hypervisor Platform (WHPX), with no Hyper-V and no libvirt. With [Windows VMs on](#what-a-machine-runs), it runs a project's Windows jobs (those of a project whose `takt.yml` declares [`windows`](/takt-yml/#windows-jobs), and jobs asking for `--feature windows-vm`) in fresh VMs, as a KVM host does: the same image and the project's own image on it, the same ephemeral worker in each VM, the same cleanup by attempt, at most two at a time, their cores and memory counted against the machine. Its other Windows jobs still run natively, and with Windows VMs off it runs only those.

It needs, once:

- **Virtualization on in the firmware** (Intel VT-x or AMD-V/SVM). Most laptops have it on.
- **The Windows Hypervisor Platform**, an optional feature of Windows. Turning it on needs an administrator once, then a restart:

  ```powershell
  Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All
  ```

- **QEMU for Windows**: `scoop install qemu` with [Scoop](https://scoop.sh), which needs no administrator, or `winget install -e --id SoftwareFreedomConservancy.QEMU`, which asks for an administrator's approval once. The worker finds it in `C:\Program Files\qemu`, `%LOCALAPPDATA%\Programs\qemu`, Scoop's folder, MSYS2's, on the PATH, or in `TAKT_QEMU_DIR`; it uses its `qemu-img.exe` and the UEFI firmware it ships (`share\edk2-x86_64-code.fd`).

The worker checks all three without an administrator (the Hypervisor Platform's own `WHvGetCapability`, and Windows' CIM for the firmware) every few minutes, and the machine's ⋯ menu and `takt capabilities` show what is missing with its fix, in the order to do it. Windows VMs can't be turned on until nothing is; `takt machine check <machine>` reads the machine again after a fix.

Each VM is a QEMU process of the worker's (`qemu-system-x86_64 -accel whpx -cpu max,-xsave,-svm,-vmx`: with XSAVE, QEMU can't read the guest's extended state back from WHPX, so the guest has no AVX; with SVM, Windows' boot loader faults), outside its Job Object so it outlives a worker restart, below normal priority (idle in Interactive mode): q35 with UEFI, the disk on virtio, user-mode networking with the VM's SSH forwarded to a port on 127.0.0.1, as on Linux. Its record is in `images\windows\vms` in Takt's cache, by which the worker lists, destroys and reaps its VMs by name, `takt-winvm-<job>-r<attempt>`. A Windows machine never builds the base image (the build presses keys at the install disc's prompt through libvirt): it pulls the one a KVM host built from the coordinator's registry, and says "waiting for the Windows image" while there is none. A fleet whose coordinator has no registry, or whose registry can't hold the image, runs Windows VMs on its KVM hosts only. Project images are built on the Windows machine itself, as on a KVM host.

### Linux containers on a Windows machine

With its Linux VM on (`takt machine set <machine> --linux-vm on`, or its ⋯ menu; off unless turned on), a Windows machine runs container jobs too, as a Mac does: in one Linux VM that starts when a job needs it and stops after 15 minutes without jobs. The VM is a WSL 2 distro of Takt's own, `takt-linux`, Windows 11 Home included. Takt never touches your own distros, your default distro or your `.wslconfig`.

It needs, once, as an administrator, then a restart:

```powershell
wsl --install --no-distribution
```

That installs WSL and turns the Virtual Machine Platform on, and needs virtualization on in the firmware. The worker checks all of it without an administrator (`wsl --status`, and Windows' CIM for the Virtual Machine Platform and the firmware) every few minutes; until nothing is missing, the setting is greyed with what is missing and its fix, and `takt capabilities` says the same.

- **The distro** is made by the first container job, with no administrator: Alpine's minimal root filesystem (about 4 MB, checked against its SHA-256) is imported with `wsl --import` into Takt's cache (`linux-vm\wsl`), then Docker Engine, Git and curl are added, and the takt build for Linux comes from the coordinator, as in a Mac's VM. That job takes a minute or two longer; later ones start the distro and Docker in a few seconds. `wsl --terminate takt-linux` stops it, and `wsl --unregister takt-linux` deletes it (the next job makes it again).
- **Size:** jobs get what WSL gives its VM, which every distro shares: the memory and processors in `.wslconfig`'s `[wsl2]` section, else WSL's defaults (half the memory, every processor). The machine offers container jobs that much, and each job's log says what it got and where from. To give it more or less, edit `%USERPROFILE%\.wslconfig` yourself and run `wsl --shutdown`.
- **Jobs** run in the project's image as on Linux, with their memory cap and CPU weight, their compose sidecars and warm caches. The job's code arrives on Windows (with Git for Windows, as for Windows jobs), and is checked out on the distro's own disk, since builds on Windows' files through WSL are many times slower; `--artifact` files are copied back to Windows, and the checkout is deleted. Its reservation counts against the machine and against the VM, Interactive mode keeps its cores and memory for you, and status and the dashboard show it with a "Linux VM" tag. Cancelling a job removes its containers in the distro.
- **Clock:** WSL's clock stops while Windows sleeps, and a distro that resumes minutes behind breaks builds (apt refuses its repositories' signatures as "not live until" a time still to come). Before each job the worker compares the distro's clock with Windows' and sets it when they are more than 5 seconds apart, saying so in the log ("takt: synced the Linux VM's clock (was 3m12s behind)"); a job never starts in a distro whose clock it couldn't set. A Mac's Linux VM gets the same check. When the machine's own clock is more than a minute from the coordinator's, the log says that too.
- **Disk:** the distro's disk is `ext4.vhdx` in Takt's cache folder. While the machine pulls its Windows image (tens of GB, with [Windows VMs](#windows-vms-on-a-windows-machine) on) the two share the disk, and the job's log says the distro's disk is slower meanwhile. Takt doesn't touch Microsoft Defender; scanning a busy virtual disk slows it too, and an exclusion for that one file is yours to decide.
- **GPUs** stay Windows': container jobs that ask for `cuda` or another GPU capability, or a devcontainer that needs a GPU, run elsewhere.
- **Windows jobs** still run natively, and with [Windows VMs](#windows-vms-on-a-windows-machine) on, in QEMU VMs beside the distro: both run on the same hypervisor.
