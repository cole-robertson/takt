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
- **getting ready** or **needs setup**: something is still downloading (a Mac's VM images), or something needs a fix, shown with the command to run. What only some jobs need is a note instead, and the machine stays ready for the rest: a Mac's Xcode image downloading, or a KVM host building its Windows image.
- **asleep**: Takt put it to sleep, and can wake it for work.
- **stopped since**: someone stopped using it. It runs nothing until someone uses it again.
- **offline** or **waiting for login**: its worker isn't connected. A Mac with FileVault that shut down cleanly waits for someone to log in after a reboot.

A machine that fails two jobs in a row for infrastructure reasons sits out a short cooldown.

## Sleep and wake

```sh
takt sleep flow
takt wake flow
takt machine set flow --auto-sleep on
```

`takt sleep` suspends a machine. `takt wake` sends it a Wake-on-LAN packet and waits up to 3 minutes for its worker to come back. Both are MCP tools too.

The dashboard shows a Sleep and Auto box on each machine Takt can sleep and wake: Sleep puts it to sleep now, and Auto is the auto-sleep toggle, filled when it is on, an outline when it is off. On an asleep machine Wake takes Sleep's place. On a machine Takt can't sleep, it shows "Can't auto-sleep". Click it for a card with the reason and the exact fix, ready to copy; once the fix is in, Check again reads the machine's power settings at once (`takt machine check <machine>` does the same). A joined machine can change its own auto-sleep; the coordinator's machine can change any machine's.

With auto-sleep on, a machine goes to sleep after 30 minutes without jobs, when nothing queued could run on it. When a queued job could run on it and no awake machine takes it, or one takes it only by overcommitting its cores, the coordinator wakes it.

Takt reads a machine's power settings and never changes them. It reads them again at least every 2 minutes, so a fix shows without restarting anything. When the machine can't be woken over the network, or can't suspend without a password, `takt sleep` refuses and prints the commands that fix it. Takt never sleeps the coordinator's machine or a machine that is running jobs.

Wake-on-LAN packets don't cross routers or Tailscale. Another awake machine on the sleeping machine's network sends the packet for the coordinator.

## Desktop mode

```sh
takt machine set laptop --desktop on
```

Desktop mode is for a machine someone works at: Takt still uses it, but keeps it responsive. It keeps 2 of the machine's cores (1 on a machine with 4 cores or fewer) and 4 GB of memory unbooked for the person, and keeps 4 GB really free; it overcommits the cores only while measured CPU stays under the share it may book (75% on an 8-core machine, at most 85% as on any machine). Jobs there run at the lowest CPU and IO priority: on Linux, `takt-jobs.slice` and each job's scope get a CPU and IO weight of 1 and a job in place runs at nice 19, a Windows VM's scope gets the same weights, and a container gets Docker's lowest weights. Jobs already running keep their priority; the next ones get the new one.

It is on by default for laptops (a machine with a battery, or a MacBook) and off for the rest, until someone sets it. The dashboard has a Desktop toggle on each machine, and `takt machines` marks the machines in Desktop mode. A joined machine can change its own; the coordinator's machine can change any machine's.

## Stop using and use again

```sh
takt stop-using zenbook
takt use-again zenbook
```

Stop using a machine you want to yourself for a while: a laptop you take on the road, a Mac you need for a demo. It takes effect at once. Takt stops every job running there, for real (its container, VM or process), and puts each back in the queue as if just submitted: the same job id, priority and sizing, and it counts as neither a failure nor a retry. Its log says "takt: zenbook was stopped, so this job went back to the queue", then shows the new run. Another machine with room runs it.

Takt runs nothing on a stopped machine, and doesn't put it to sleep or wake it, for queued work or anything else. It stays joined and its stats keep showing; `takt machines`, `takt status` and the dashboard say "stopped since 14:05". `takt pause` and `takt resume` still work as other names for the same commands, and `takt machine set zenbook --paused on|off` does the same.

On a joined machine, `takt stop-using` and `takt use-again` with no machine name act on that machine. A joined machine can stop only itself; the coordinator's machine can stop any machine, including itself by its hostname. The dashboard has a Stop using button on each online machine, the rightmost of its controls, and a Use for jobs button on a stopped one.

A queued job that only stopped machines could run, such as a `--here` job or one needing a feature only that machine has, says so, for example "waits for mac-mini to be used again", and runs once someone uses it again. A stop lasts until someone uses the machine again, through restarts of the coordinator and the machine.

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

When no machine offers a capability, the job waits and says so: "needs vaapi: no machine has it". An NVIDIA card whose Docker has no NVIDIA runtime shows a note on its machine with the command that adds it, and a `cuda` job says "needs cuda: chalk's Docker can't use its GPU yet (see the note on chalk)".

Metal in a macOS VM is Apple's paravirtualized GPU: Metal works, but it is slower than the Mac's own GPU and lacks some of its features, so check that a Metal-heavy job runs there before relying on it.

## Macs

A Mac runs `takt worker` and Tart, nothing else. Each macOS job runs in a fresh Tart VM that is deleted afterwards: the base image for most jobs, and an image with Xcode for jobs that need `xcode` or `ios-simulator`. A Mac runs at most two macOS VMs at a time, as Apple's licence allows. Linux container jobs run on the Mac too, in one Linux VM that starts on demand and stops after 15 minutes without jobs.

A Mac downloads its VM images by itself after joining. It shows as getting ready until the images it needs are in.

## Windows

Windows jobs (`--feature windows`, or `runs-on: windows` in `takt.yml`) run like GitHub's hosted Windows runners: each in a fresh Windows 11 VM that is thrown away afterwards. The VMs run on Linux x86_64 machines with KVM (chalk and flow), at most two at a time on each.

```sh
takt run --name "fastframe: windows tests" --feature windows --cores 4 --mem 8G -- cargo test --workspace
```

- **The command** goes to `cmd.exe` as it is (`cmd /c` semantics): `takt run --feature windows -- cargo build` runs `cargo build`, and a command with `&&` or pipes can be one quoted string. PowerShell is there as `powershell`, and Git for Windows' `bash` as on GitHub's runners.
- **The checkout** is copied into the VM as `C:\w`, uncommitted changes included, with a shallow `.git` (the snapshot and `origin/main`, like a checkout with fetch depth 1). Symlinks arrive as files naming their target, as Git for Windows checks them out. `--artifact` files come back before the VM goes.
- **Secrets and `--env`** are set in the job's environment in the VM only. A `PATH` or `HOME` from Linux is left out.
- **The image** has Git for Windows and OpenSSH (Takt reaches the VM over SSH on a localhost port), and no sleep, Windows Update, search indexing or Defender scans of `C:`. A project's `[prepare]` step, a POSIX command, doesn't run there.
- **Speed:** a job's VM answers 10 to 25 seconds after it starts, so a short command takes about 20 seconds in all.
- **Sizes:** the VM gets the job's cores (at least 2) and memory (at least 4 GB, what Windows 11 needs); its memory is the job's cap.

### Where the image comes from

No image is kept anywhere: each KVM host builds its own, the way [dockur/windows](https://github.com/dockur/windows) does. It downloads Windows 11 Enterprise Evaluation from Microsoft's own servers (about 8 GB), the virtio drivers from Fedora, Git for Windows and OpenSSH from GitHub, and installs Windows unattended. That takes about 20 minutes on chalk (12 to download, 8 to install and set up); the machine shows a note with how far it is ("Windows image: downloading Windows 34% of 7.7 GB", then installing, setting up, and a test boot), and Windows jobs wait for it: "needs windows: chalk is building its Windows image (34%)". Other jobs run there meanwhile.

The evaluation runs 90 days, which suits throwaway test VMs. From day 85 the host builds a new image beside the old one, which serves jobs until the new one replaces it; at 90 days an image that couldn't be replaced stops taking jobs. A failed build is tried again after an hour, with the error in the note and the whole log in `build.log` next to the image.

The image lives in `/mnt/scratch-disk/takt/images/windows` (or in the worker's cache when there is no scratch disk, which the note says), and needs 60 GB free to build. `TAKT_WINDOWS_IMAGE_DIR` moves it; `TAKT_WINDOWS_VMS=off` in the worker's environment keeps a machine out of Windows VMs.

### Setting up a KVM host

The worker needs libvirt, QEMU and the OVMF firmware, and the user in the `kvm` group (most distros open `/dev/kvm` to logged-in users already). Until they are in, the machine shows a note with the command, for example on Arch:

```sh
sudo pacman -S --needed libvirt qemu-system-x86 qemu-img edk2-ovmf
```

Takt uses libvirt's per-user session (`qemu:///session`): no system daemon to enable, no `libvirt` group, and no bridge or firewall changes, since jobs only need outbound network through QEMU. No TPM emulator or Secure Boot firmware is needed either: the answer file skips Windows 11's TPM and Secure Boot checks, as dockur's does. Each job's VM is named `takt-win-<job>-r<attempt>`; `virsh -c qemu:///session list` shows the running ones, and the worker destroys those of jobs that ended and deletes their disks. Each VM runs in a scope of its own in `takt-jobs.slice` (`takt-vm-<name>.scope`), capped at its memory plus 1 GB, so it never counts as your session even when your own `virsh` started libvirt's daemon.

```sh
takt worker windows-image status       # where the image is and how far a build got
takt worker windows-image build        # build one now, in the foreground
takt worker windows-run -- cmd /c ver  # this checkout in a fresh VM, without a coordinator
```

Windows machines themselves join as Linux-container workers through Docker Desktop. Windows-only software that needs real hardware attached stays outside Takt.
