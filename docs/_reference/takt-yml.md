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
  OPENAI_API_KEY: $(op-cache read "op://RubyLLM/OpenAI/credential")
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
      HEYGEN_API_KEY: $(op-cache read "op://Plenty/HeyGen/credential")
```

```sh
takt run test                  # the test job
takt run --mem 10G system      # flags win over takt.yml
takt submit lint               # returns the job id at once
takt run -- bin/rails test     # any command, as always
```

Over MCP, `submit` takes `job` instead of `command`: `{"job": "test", "work_dir": "/path/to/repo"}`.

## Running a named job

`takt run <job>` runs the job when the word is a job in the project's `takt.yml` (found from the working directory up to the repository root). Anything else means what it always did:

- `takt run -- test` runs the command `test`; `--` always means a command follows.
- A word `takt.yml` doesn't name runs as a command, and Takt says so in one line when the project has jobs.
- Several words (`takt run make test`) are a command.

Flags given on the command line win over the job's keys: `--mem`, `--cores`, `--gpu-mem`, `--timeout`, `--priority`, `--name`. `--feature`, `--env` and `--artifact` add to the job's. The job's name is its name in history, `takt status` and the dashboard, so Takt sizes it from its own past runs; `--name` replaces it.

## Top-level keys

| Key | Description |
| :--- | :--- |
| `image` | The image Linux jobs run in: an image (`ruby:3.4`, `ghcr.io/owner/ci:latest`), a Dockerfile path (`ci/Dockerfile`), or `.devcontainer`. Leave it out and Takt detects the `.devcontainer`, else a root `Dockerfile`. |
| `prepare` | A command run before each job, where the job runs: inside its image or its macOS VM, never for `--here` or in a Windows VM. A failing prepare fails the job. |
| `secrets` | Secrets every job gets, as environment variables. See [Secrets](#secrets). |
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

Job names take letters, digits and `_ . : -`, starting with a letter or digit.

## Secrets

Each secret is an environment variable in the job, read on the submitting machine when the job is submitted, sealed to the key of the worker that runs it, and masked in its log. Values never reach the coordinator's database, the dashboard, status or MCP output.

| Form | Where the value comes from |
| :--- | :--- |
| `NAME:` (bare) | The submitter's environment variable `NAME`. |
| `NAME: { from_env: OTHER }` | The submitter's environment variable `OTHER`. |
| `NAME: { from_file: config/master.key }` | A file inside the repository (trimmed). From a linked worktree, the main checkout's copy is used when the worktree has none, for gitignored keys. |
| `NAME: <value>` | The value, expanded the way a double-quoted value in a `.env` file is: `$VAR`, `${VAR}` and `$(command)` expand, in the repository root. `$(op-cache read "op://Vault/Item/field")` reads 1Password. Write `\$` for a literal dollar sign. |
| `secrets: [A, B]` | Shorthand for `A:` and `B:`, from the submitter's environment. |

A secret that can't be read (an unset variable, a failing command, a lookup over 60 seconds) is named in one line at submit, and the job runs without its secrets. Commit only references: a secret's value never belongs in `takt.yml`.

## Unknown keys and errors

A key Takt doesn't read is named in one line when a job is submitted and otherwise ignored, so a `takt.yml` written for a newer Takt still runs on an older one. A value Takt can't use is an error that names the file, line and key:

```text
takt: takt.yml:7: jobs.test.mem: "6Q" is not a size (use 512M or 6G)
takt: takt.yml:4: jobs.ios.runs-on: on:mac-mini names a machine; say what the job needs (darwin, cuda, vaapi, arm64...) and Takt places it
```

## `takt.toml`

Projects with a [`takt.toml`](/takt-toml/) keep working unchanged. When a project has both, `takt.yml` wins key by key and `takt.toml` fills in the rest: the image (its `image` or `dockerfile`, as one choice), `[prepare]`, and each secret `takt.yml` doesn't name. Named jobs live only in `takt.yml`. Moving over is a few lines:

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
