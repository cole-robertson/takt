---
layout: default
title: takt.yml Reference
nav_order: 4
description: Name a project's jobs, their needs and their secrets in takt.yml, then run them with takt run <job>.
---

# `takt.yml` Reference

Takt needs no config: `takt run -- <command>` runs anything, in the project's `.devcontainer` or `Dockerfile`, sized from history, wherever there is room. `takt.yml` is optional. It names the jobs a project runs again and again, so agents type `takt run test` instead of the command, its size and its needs every time.

```yaml
image: .devcontainer           # optional; detected otherwise
prepare: bin/setup --skip-server

secrets:
  RAILS_MASTER_KEY: { from_file: config/master.key }
  OPENAI_API_KEY: $(pass show openai/api-key)
  GITHUB_TOKEN:                # bare: the submitter's GITHUB_TOKEN

jobs:
  lint: bin/rubocop
  test:
    run: bin/rails test
    mem: 6G
  system:
    run: bin/rails test:system
    mem: 8G
    cores: 4
    timeout: 30m
    artifacts: tmp/screenshots/
  ios:
    run: xcodebuild test -scheme App -destination 'platform=iOS Simulator,name=iPhone 16'
    runs-on: [darwin, xcode]
  render:
    run: script/render
    runs-on: nvenc      # the capability it uses, not a vendor
    gpu-mem: 8G
  transcode:
    run: script/transcode
    runs-on: vaapi      # AMD or Intel video engine, through /dev/dri
    secrets:
      VIDEO_API_KEY: $(pass show video/api-key)
```

```sh
takt run test                  # the test job
takt run --mem 10G system      # flags win over takt.yml
takt run --detach lint         # returns the job id at once
takt run -- bin/rails test     # any command, as always
```

Over MCP, `run` takes `job` instead of `command`: `{"job": "test", "work_dir": "/path/to/repo"}`.

## Running a named job

`takt run <job>` runs the job when the word is a job in the project's `takt.yml` (found from the working directory up to the repository root). Anything else means what it always did:

- `takt run -- test` runs the command `test`; `--` always means a command follows.
- A word `takt.yml` doesn't name runs as a command, and Takt says so in one line when the project has jobs.
- Several words (`takt run make test`) are a command.

Flags given on the command line win over the job's keys: `--mem`, `--cores`, `--gpu-mem`, `--timeout`, `--priority`, `--name`. `--feature`, `--env`, `--artifact` and `--with` add to the job's. The job's name is its name in history, `takt status` and the dashboard, so Takt sizes it from its own past runs; `--name` replaces it.

## Top-level keys

| Key | Description |
| :--- | :--- |
| `image` | The image Linux jobs run in: an image (`ruby:3.4`, `ghcr.io/owner/ci:latest`), a Dockerfile path (`ci/Dockerfile`), or `.devcontainer`. Leave it out and Takt detects the `.devcontainer`, else a root `Dockerfile`. |
| `prepare` | A command run before each job, where the job runs: inside its image or its macOS VM, never for `--here` or in a Windows VM. It stops at its first failing command, and the job fails with "prepare failed (exit N)" without running. |
| `secrets` | Secrets every job gets, as environment variables. See [Secrets](#secrets). |
| `windows` | What the project's Windows jobs need: `setup`, a PowerShell script, and `env`. See [Windows jobs](#windows-jobs). |
| `with` | Other local git repositories every job builds against, one or a list, relative to `takt.yml`'s folder (`../lib`) or absolute. See [Build against another local repository](#build-against-another-local-repository). |
| `jobs` | Named jobs. Each is a command (`lint: bin/rubocop`) or a set of the keys below. |

## Job keys

| Key | Description |
| :--- | :--- |
| `run` | The command, run with `sh -c` in the job's working directory. Required. |
| `runs-on` | What the job needs, one or a list: `darwin` (a fresh macOS VM), `xcode`, `ios-simulator`, `windows` (a fresh Windows 11 VM, its command run by `cmd.exe`), `arm64`, `amd64`, or a GPU capability (`cuda`, `nvenc`, `vaapi`, `vulkan`, `opengl`, `rocm`, `metal`; plain `gpu` still means `cuda`, with a note). Never a machine: `on:<machine>` is refused. Leave it out and the job runs on any Linux machine with room. |
| `cores` | CPU cores. Leave it out to size from history. |
| `mem` | Memory: `512M`, `6G`. Leave it out to size from history. |
| `gpu-mem` | GPU memory: `8G`, or megabytes. |
| `timeout` | Seconds (`1500`) or a duration (`25m`, `2h`). Default one hour. |
| `priority` | `P0` (landing), `P1` (checks, the default), `P2` (explore), `P3` (idle). |
| `here` | `true` runs it on the submitting machine, in the checkout as it is: only for jobs that need this machine's running services or attached devices. |
| `env` | Plain environment variables, `NAME: value`. Not for secrets. |
| `secrets` | This job's own secrets, on top of the top-level ones (a name here wins). |
| `artifacts` | Paths or globs copied back to the working directory after the job, one or a list. |
| `with` | Other local git repositories this job builds against, on top of the top-level ones, like `--with`. |

Job names take letters, digits and `_ . : -`, starting with a letter or digit.

## Windows jobs

For Windows jobs, declare what they need in `takt.yml` under `windows`: Takt installs it once into the project's own Windows image, and every Windows job of the project starts from a fresh copy of it, the way a CI image has a project's tools.

```yaml
windows:
  setup: |
    winget install --id RubyInstallerTeam.RubyWithDevKit.3.4 -e --silent --accept-package-agreements --accept-source-agreements
    gem install bundler
  env:
    RUBYOPT: -W0
jobs:
  test-windows:
    run: bundle install && bundle exec rspec
    runs-on: windows
```

| Key | Description |
| :--- | :--- |
| `setup` | A PowerShell script, one step a line (a step goes on over the next lines while a bracket or a here-string is open, or the line ends with `` ` ``, `|` or `,`). The steps run in order as the VM's administrator, in one PowerShell session: variables carry over, and `PATH` is read again from the registry after each step, so what one step installs is on the `PATH` of the next. A step fails when it throws or when its last program exits non-zero; the setup stops there. `winget` is ready before the first step: registered, with its own source's index installed and updated. The Microsoft Store source (`msstore`), which asks for an agreement and the machine's region on first use, is removed; a step can `winget source add` it back. |
| `env` | Variables, `NAME: value`, set for the whole machine in the image: every job of the project has them, and so do the setup's steps. `PATH` is refused; add to it in `setup`, which keeps what installers put there. |

- **When it is built:** the first Windows job of the project on a KVM host builds the image and waits for it, saying how far it is in its log: "building workstation's Windows image for ruby_llm (setup step 2 of 3): gem install bundler", and every 5 minutes on a long step. The job's timeout counts from when its own VM starts, never the build, which may take up to two hours. Later jobs start from the image at once. The build is part of that job: its setup VM runs within the job's cores and memory (ask `--mem 8G` for installers such as Build Tools), the dashboard shows the job building its Windows image, and if the job ends first (cancelled, or retried elsewhere) the setup VM goes with it. A worker waits to update until a build on it is done. The build needs 40 GB free in Takt's cache directory.
- **What keys it:** a hash of `setup`, `env`, what Takt runs around them, and the fleet's Windows base image; never the project's name or folder. Every checkout that asks for the same thing (each worktree of a repository, or another repository with the same `setup`) shares one image and one build. Change any of them and the next job builds a new image; nothing else does, so a setup that installs "the latest" of something keeps the version it got until then. The project's name only labels the image in logs.
- **Sharing:** when more than one machine has Windows VMs on, the host that built it pushes it, compressed, to the coordinator's registry (when the registry's disk stays above its free-space reserve), and the other hosts download it instead of building it.
- **A failing setup** fails the job with the setup's output in its log, and adds a line to the dashboard's event log. Later jobs fail at once with the same log until `setup`, `env`, the base image or Takt's own steps around the setup change, a day passes, or a job runs with `takt run --no-cache`.
- **Where they run:** the project's Windows jobs run only in VMs from its image, never on a Windows machine of the fleet that happens to have the tools (a job that passed there could fail in the VM). `--feature windows-native` (or `runs-on: windows-native`) runs a job on a Windows machine instead, as it is, without the setup.
- **Cleanup:** an image unused for 30 days goes, and so does one made on a base image that was replaced, as the [disk policy](/machines/#disk) says.

Build Tools for C and C++ (MSVC, for Rust and native extensions) install the same way. Rust finds them by itself; `cl` and `link` on `PATH` need Visual Studio's environment, which a last step can copy into the machine's:

```yaml
windows:
  setup: |
    winget install --id Microsoft.VisualStudio.2022.BuildTools -e --silent --accept-package-agreements --accept-source-agreements --override "--quiet --wait --norestart --add Microsoft.VisualStudio.Workload.VCTools --includeRecommended"
    git clone --depth 1 https://github.com/microsoft/vcpkg C:\vcpkg
    C:\vcpkg\bootstrap-vcpkg.bat -disableMetrics
    C:\vcpkg\vcpkg install glew:x64-windows-static
    $vs = & "${env:ProgramFiles(x86)}\Microsoft Visual Studio\Installer\vswhere.exe" -latest -products * -property installationPath
    cmd /c "`"$vs\VC\Auxiliary\Build\vcvars64.bat`" >nul && set" | ForEach-Object { if ($_ -match '^(PATH|INCLUDE|LIB|LIBPATH)=(.*)$') { [Environment]::SetEnvironmentVariable($Matches[1], $Matches[2], 'Machine') } }
  env:
    VCPKG_INSTALLATION_ROOT: C:\vcpkg
```

## Build against another local repository

An app often builds against a library you are changing in another checkout beside it, one that isn't pushed yet. `--with <folder>` (repeatable), or `with:` in `takt.yml`, ships that repository with the job, exactly as Takt ships the job's own: its `HEAD` plus uncommitted edits and untracked files that aren't gitignored. Nothing needs pushing.

On the machine that runs the job, each repository is checked out where it sits relative to the job's own checkout on your machine. With the app at `src/app` and the library at `src/fastlib`, the job's root holds `app/` and `fastlib/` side by side, so the app's `../fastlib` is the library there too, in a container, a macOS or Windows VM alike. Takt finds the deepest folder that holds all of them and recreates the layout below it: `src/apps/app` with `src/libs/fastlib` becomes `apps/app` and `libs/fastlib`.

```sh
cd ~/src/app
takt run --with ../fastlib -- cargo test
```

```yaml
# takt.yml
with: ../fastlib          # every job; relative to this file's folder
jobs:
  test:
    run: cargo test
    with: [../fastlib-ui] # this job too
```

Each job also gets `TAKT_WITH_<NAME>`, the absolute path of each repository in the job, for tools that need one: `--with ../fastlib` sets `TAKT_WITH_FASTLIB`, and `../fast-lib` sets `TAKT_WITH_FAST_LIB`.

### Cargo

Point the dependency at the library's folder by a relative path, in a `[patch]` for the source it normally comes from. Keep it out of the committed `Cargo.toml` with an untracked `.cargo/config.toml` in the app (untracked files ship; gitignored ones don't). Paths in it are from the app's folder:

```toml
# .cargo/config.toml, untracked
[patch."https://github.com/example/fastlib"]
fastlib = { path = "../fastlib" }
fastlib-ui = { path = "../fastlib/crates/fastlib-ui" }
```

Or give the patch to cargo for one command, with paths from the working directory:

```sh
takt run --with ../fastlib -- cargo test --config 'patch."https://github.com/example/fastlib".fastlib.path="../fastlib"'
```

The patch changes `Cargo.lock`, so leave out `--locked` for these runs.

### npm and Go

- npm and pnpm: `"fastlib": "file:../fastlib"` in `package.json`, or an override (`"pnpm": { "overrides": { "fastlib": "link:../fastlib" } }`).
- Go: an untracked `go.work` with `use ( . ../fastlib )`, or `replace example.com/fastlib => ../fastlib` in `go.mod`.

### What Takt checks

- Each folder must be in a git repository; Takt ships its repository's top folder. A folder that isn't is refused, naming it.
- The repositories must share a folder below the filesystem's root (a library at `/opt/fastlib` beside an app in your home folder is refused: keep them under one folder), and none may hold another (a library inside the app ships with it, as a submodule).
- Two repositories with the same folder name would share one `TAKT_WITH_<NAME>`, so Takt refuses that too.
- An identical job attaches to a running one only when every `--with` snapshot matches as well. The image is built from the job's own repository only, so a library change never rebuilds it; package caches stay warm.
- A `--here` job runs in your checkout, beside the others as they are: `--with` ships nothing then, and the job still gets `TAKT_WITH_<NAME>`.

## Secrets

Each secret is an environment variable in the job, read on the submitting machine when the job is submitted, sealed to the key of the worker that runs it, and masked in its log. Values never reach the coordinator's database, the dashboard, status or MCP output.

| Form | Where the value comes from |
| :--- | :--- |
| `NAME:` (bare) | The submitter's environment variable `NAME`. |
| `NAME: { from_env: OTHER }` | The submitter's environment variable `OTHER`. |
| `NAME: { from_file: config/master.key }` | A file inside the repository (trimmed). From a linked worktree, the main checkout's copy is used when the worktree has none, for gitignored keys. |
| `NAME: <value>` | The value, expanded the way a double-quoted value in a `.env` file is: `$VAR`, `${VAR}` and `$(command)` expand, in the repository root. `$(pass show api/key)` reads a password manager; any command that prints the secret works. Write `\$` for a literal dollar sign. |
| `secrets: [A, B]` | Shorthand for `A:` and `B:`, from the submitter's environment. |

A secret that can't be read (an unset variable, a failing command, a lookup over 60 seconds) is named in one line at submit, and the job runs without its secrets. Commit only references: a secret's value never belongs in `takt.yml`.

## Unknown keys and errors

A key Takt doesn't read is named in one line when a job is submitted and otherwise ignored, so a `takt.yml` written for a newer Takt still runs on an older one. A value Takt can't use is an error that names the file, line and key:

```text
takt: takt.yml:7: jobs.test.mem: "6Q" is not a size (use 512M or 6G)
takt: takt.yml:4: jobs.ios.runs-on: on:build-mac names a machine; say what the job needs (darwin, cuda, vaapi, arm64...) and Takt places it
```

## From `takt.toml`

Takt still reads a `takt.toml` from an earlier Takt, for now: when a project has both, `takt.yml` wins key by key and `takt.toml` fills in the rest, and every submit that reads it says so. `takt config migrate` writes the `takt.yml` (and leaves `takt.toml` for you to delete); by hand it is a few lines:

```toml
dockerfile = "ci/Dockerfile"
[prepare]
command = "bin/setup"
[secrets]
RAILS_MASTER_KEY = { from_file = "config/master.key" }
```

```yaml
image: ci/Dockerfile
prepare: bin/setup
secrets:
  RAILS_MASTER_KEY: { from_file: config/master.key }
```

`takt init` writes a commented `takt.yml` when the project has none.
