---
layout: default
title: Run Windows and macOS jobs
nav_order: 3
description: "Every job runs in a fresh box that fits it: containers, macOS VMs, Windows VMs, a Linux VM on a Mac, WSL2 on Windows, and GPUs by capability."
---

# Run Windows and macOS jobs

A job says what it needs. Takt runs it in the box that fits and throws the box away afterwards:

| Job needs | Runs in | Where |
| :--- | :--- | :--- |
| nothing special | the project's container image (`.devcontainer/` or `Dockerfile`) | any Linux machine; a Mac's Linux VM; a Windows machine's WSL2 distro |
| `darwin`, `xcode`, `ios-simulator` | a fresh macOS VM ([Tart](https://tart.run)) | a Mac with Apple silicon, at most two at a time |
| `windows` | a fresh Windows 11 VM, or a joined Windows machine | an x86_64 Linux machine with KVM, or a Windows machine with QEMU |

A machine that runs a job natively comes before one that would run it in a VM: a Linux machine's own Docker before a Mac's Linux VM or a Windows machine's WSL2, a Windows machine before a Windows VM. A job never waits for a native machine, and when it runs in a VM anyway its log says why. One machine builds a project's image and pushes it to the coordinator's registry; the others pull it. Package and build caches persist per project on each machine. Nothing a project needs is installed on any host.

What a machine runs besides containers is a setting in its ⋯ menu on the dashboard, or:

```sh
takt machine set build-box --windows on    # Windows VMs (off by default)
takt machine set mac-mini --macos off      # macOS VMs (on by default on a Mac)
takt machine set laptop --linux-vm on      # the Linux VM for containers (on for a Mac, off for Windows)
```

## macOS

A Mac runs the worker and Tart, nothing else. Each macOS job gets a fresh VM, deleted afterwards, so your Mac stays as you left it. A VM that doesn't boot within 5 minutes, or that Tart loses while it boots, is deleted and replaced once by a fresh one, and the job's log says so; only a second one that doesn't come up loses the job. macOS VMs run only from a logged-in session, so on a Mac Takt installs for you and starts at your login; with FileVault the Mac needs a login after a restart. A Mac installed with `--whole-machine` starts at boot instead, and runs Linux container jobs only. Linux container jobs run in one Linux VM that starts on demand and stops after 15 idle minutes. It gets all of the Mac but what macOS keeps (at least 4 GB or a quarter of its memory, and 2 cores): macOS gives a VM memory only as it uses it, so the Mac lends what its jobs use, not the VM's size. When its disk runs short and the Mac has room, Takt grows it by half once no job runs in it, and the event log says so; when the Mac hasn't the room, the dashboard gives the command to run once you've made some. Apple's licence allows two macOS VMs per Mac, and Takt keeps to it.

## Windows

Windows jobs (`--feature windows`) run like GitHub's hosted runners: each in a fresh Windows 11 VM with its own short-lived worker, destroyed when the job ends. A short command takes 16 to 19 seconds end to end. One host builds the Windows image from Microsoft's download servers and shares it through the registry.

Declare a project's Windows tools once, and Takt bakes them into the project's own Windows image; every Windows job starts from a fresh copy:

```yaml
windows:
  setup: |
    winget install --id RubyInstallerTeam.RubyWithDevKit.3.4 -e --silent --accept-package-agreements --accept-source-agreements
    gem install bundler
```

The image is keyed by a hash of the setup, so every checkout with the same setup shares it. See [`takt.yml`](/takt-yml/#windows-jobs).

A Windows PC can join too, with no administrator, and the join line sets it up: Git for Windows, and, after one explained administrator prompt, what its VMs need. It runs Windows jobs natively, faster than a VM boots, and Takt prefers it when it has room. With QEMU and the Windows Hypervisor Platform it also runs Windows VMs, Windows 11 Home included, so jobs never touch your own install. With its Linux VM on, it runs Linux containers via WSL2, in a distro of Takt's own, tested on real hardware; Takt never touches your own distros or your `.wslconfig`. Windows VMs on a Windows machine run under QEMU with the Windows Hypervisor Platform (tested on a Windows 11 Home laptop), started with `-cpu max,-xsave,-svm,-vmx`: QEMU can't read a guest's extended state back from WHPX, so those VMs have no AVX.

For a project whose `takt.yml` declares `windows`, jobs run only in VMs from its image, so a pass means the same thing everywhere. `--feature windows-native` sends one to a Windows machine instead.

## GPUs

Ask for the capability, not a vendor: `cuda`, `nvenc`, `vaapi`, `vulkan`, `opengl`, `rocm` or `metal`. Each machine offers only what its jobs can really use, and `--gpu-mem` reserves GPU memory. Metal runs in the macOS VM, on Apple's paravirtualized GPU.
