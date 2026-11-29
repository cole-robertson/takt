---
name: takt
description: Run heavy builds, tests, browsers, renders, and evals through Takt across your machines instead of locally in the agent session.
license: MIT
metadata:
  version: "0.2.0"
---

# Work with Takt

Takt runs heavy work on whichever of your machines fits, and tells you when it is done. It queues work and never vetoes it: a busy fleet means wait for the result, never skip verification.

At the start of a session run `takt protect --self` (or the MCP `protect` tool), so a runaway job is stopped before your session is.

## Send heavy work to Takt, never run it in your session

Test suites, compilers, game builds, browsers, renders and evals go through `takt run` (or MCP `submit`), with a clear `--name` and a realistic size:

```sh
takt run --name "Chat with Work: full CI" --cores 8 --mem 14G -- bin/ci
takt run --name "ZapFast: clippy" --cores 8 --mem 8G -- cargo clippy --workspace --locked
```

Repeated jobs with the same `--name` can drop `--mem` and `--cores`: Takt sizes them from history. Every result says what the job used next to what it asked.

## Where it runs

- **Linux jobs run in the project's own container.** Takt finds the image itself: a `.devcontainer/`, else a root `Dockerfile`. It builds the image once per machine and rebuilds when the Dockerfile or a lockfile changes. Sidecars (Postgres, Redis) come from the devcontainer's compose file. Package and build caches (cargo, Gradle, npm, ccache, Go) persist per project.
- **The host** runs jobs that need macOS or Xcode (`--feature darwin`), Windows (`--feature windows`), this machine's own services or a dev server (`--feature local`), or `--host`. Host mode needs the tools on the machine already.
- A GPU: `--gpu-mem 8000` or `--feature cuda`, and the container gets the GPU.

When the project has no Dockerfile or devcontainer, add one (the tools only, the checkout is mounted at run time) rather than install things on machines. When detection is ambiguous, `takt.toml` takes one line: `dockerfile = "ci/Dockerfile"` or `image = "ruby:3.4"`.

## Code in, results out

Each job runs a clean snapshot of your checkout, uncommitted changes included. Bring files back with `--artifact 'out/*.mp4'`, send extra files with `--input`, chain with `--after <job>`, and apply a job's code changes with `takt pull <job>`.

## Secrets and environment

Secrets go in `takt.toml`'s `[secrets]` (`RAILS_MASTER_KEY = { from_file = "config/master.key" }`): sealed to the worker, never on disk or in logs. Plain values go on `--env NAME=VALUE`. Every job gets `TAKT_JOB_ID`, `TAKT_CORES` and `TAKT_MEM_MB`; size test parallelism from them.

## Never poll

`takt run` and `takt wait <id>` block until the job ends; MCP `submit` answers inline within 10 seconds or tells you when it finishes. Don't loop on `takt status`.
