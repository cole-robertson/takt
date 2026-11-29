---
name: takt
description: Run heavy builds, tests, browsers, renders, and evals through Takt across your machines instead of locally in the agent session.
license: MIT
metadata:
  version: "0.1.0"
---

# Work with Takt

Takt is a pure job runner across your machines (Linux, macOS, Windows). It queues work and never vetoes a task: a busy machine means wait for your result, never skip verification.

## First step: protect your session and ensure `takt.toml`

1. At the start of a session, call `takt protect --self` (or the `takt` MCP `protect` tool). It is a fast no-op if your session is already protected:
   - **Linux**: attaches your session process tree to its own systemd scope in `takt-agents.slice` (`MemoryLow` guaranteed, `oomd` avoid), under `takt.slice`, so runaway jobs in `takt-jobs.slice` are always reclaimed and OOM-killed before your session. New sessions started with `takt agent --name <agent> -- <cmd>` are protected from launch.
   - **macOS**: Takt reserves active coding-agent RSS plus 1.5 GB desktop headroom during admission and enforces job `--mem` caps with a live RSS watchdog (macOS has no systemd cgroups).
   - **Windows**: Takt enforces job `--mem` caps via Windows Job Objects and reserves headroom during admission.

2. **Every repository you run work in must have a `takt.toml` at its root.** If it is missing, run `takt init` (or write one from the template below) and commit it with the project's normal workflow before your first `takt run`. Never use `--feature local` as a substitute for a missing `takt.toml` (without one, Takt still ships git repos anyway, but `takt.toml` makes `[prepare]` and `requires` explicit):

```toml
requires = ["cargo"] # or ["ruby", "chrome"], ["go"], ["node"], ["nix"]

[prepare]
command = "cargo fetch" # one-time per-worker setup, cached by inputs hash
inputs  = ["Cargo.lock"]

# [secrets] # only if the job needs secrets (sealed to worker pubkey, never on disk)
# RAILS_MASTER_KEY = { from_file = "config/master.key" }
```

## Send heavy work to Takt, not your session

Never run full test suites, compilers, browsers, video renders, or evals directly inside your session. Hand them to `takt run` (or the `takt` MCP `submit` tool) with realistic `--mem`, `--cores`, and a short human `--name` describing what the job does and for which project:

```sh
# Full test suite (realistic size: 8 cores, 14 GB, priority P0 for landings / P1 default)
takt run --name "Chat with Work: full CI" --priority P1 --cores 8 --mem 14G -- bin/ci

# Unit tests with a branch database (plain env var via --env)
takt run --name "Chat with Work: unit tests" --cores 4 --mem 4G --env TEST_DATABASE=app_test_fix -- bin/rails test

# Quick lint or single check
takt run --name "Chat with Work: RuboCop" --cores 2 --mem 2G -- bin/rubocop
```

Always pass `--name` as a clear human title (e.g. `"Chat with Work: tests (no browser), shard 1/2"`), never raw shell fragments. Priority classes are `P0` (urgent/landing), `P1` (default checks/tests), `P2` (exploratory), and `P3` (idle/best-effort).

Every finished job reports what it actually used next to what was asked (`used 3.1G of 14G asked, 5.2 of 8 cores, 7m12s on flow`) and warns when a job consistently over-asks. For repeated jobs with a consistent `--name`, you can omit `--mem` and `--cores` and Takt sizes from recent history (p95 + margin); for new jobs, pass a realistic size and read the usage report to tune it.

Never pass `--feature local` except when the job genuinely needs this machine's local services, hardware (GPU, attached device), or a dev server you will browse. A missing `takt.toml` is **not** a reason to pin local: any git repository ships automatically to any idle machine that has the required tools (`cargo`, `nix`, `go`, `node`, `ruby`, detected from the command or listed in `requires`). Run `takt init` in a repo to generate a starter `takt.toml` with `[prepare]` and `requires`.

## Chain jobs and bring results back

Every job takes a clean git snapshot of your code (plus any `--input` files) and returns a code commit if code changed (plus any `--artifact` files):

```sh
# 1. Generate or render on whichever machine fits, bringing back a binary artifact
JOB=$(takt submit --cores 4 --mem 8G --input clip.mov --artifact 'renders/*.mp4' -- ./render.sh | awk '{print $1}')

# 2. Chain tests onto that job's result commit (stops automatically if JOB fails)
takt run --after "$JOB" --cores 4 --mem 4G -- bin/rails test

# 3. Apply code changes from a job into your branch only when you want them
takt pull "$JOB"
```

## Secrets vs plain environment variables

- **Secrets** (`RAILS_MASTER_KEY`, API tokens) belong in `[secrets]` in `takt.toml` (`from_env` or `from_file`). Takt seals them to the chosen worker's public key and injects them only into the job's process environment; they never touch disk, logs, or SQLite.
- **Plain values** (`TEST_DATABASE`, `CI_PART`, `RAILS_ENV`) go on the command line with repeatable `--env NAME` or `--env NAME=VALUE` (or `env` on MCP `submit`). Takt never forwards your whole shell environment.
- **Sizing env vars**: Takt automatically exports `TAKT_JOB_ID`, `TAKT_CORES`, and `TAKT_MEM_MB` into every job so test runners and builds can size parallelism to the job's reservation (e.g. `PARALLEL_WORKERS=${TAKT_CORES:-4}`) instead of spawning one worker per host core and hitting the memory cap.

## Never poll

Do not loop on `takt status` asking "done yet?". Use `takt run` or `takt wait <job-id>` (which block until completion), or MCP `submit` (which returns inline for commands under 10 seconds and pushes completion otherwise).

## Land with plain Git

Takt never touches `main` or GitHub. Land your branch with plain Git:

```sh
takt pull "$JOB"                # if a job produced code changes you want
git fetch origin main && git rebase origin/main
takt run --cores 8 --mem 14G -- bin/ci
git push origin HEAD:main       # if rejected because main moved, rebase and repeat
```

## Required system tools (`takt doctor`)

Projects can list required CLI binaries in `takt.toml` (`requires = ["mutool", "pdftoppm", "vips", "chrome"]`). Workers report which tools they have, Takt never places jobs on a machine missing one, and missing-tool failures count as infrastructure. Run `takt doctor [machine]` to see missing tools and the exact install command per OS (`takt doctor --fix` installs via Homebrew on macOS without sudo; elsewhere it prints the one install command for a human or an allowed agent). Everything without root stays in `[prepare]`.
