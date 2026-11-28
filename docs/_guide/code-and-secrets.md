---
layout: default
title: Code Shipping and Secrets
nav_order: 5
description: Git for code, files for the rest, sealed env secrets, chains with --after, and automatic landing with --onto main.
---

# Code Shipping, Chains, and Secrets

Agents only type `takt run -- <command>` from where they are. When a repository has a `takt.toml` at its root, Takt moves the code, prepares the worker once per lockfile hash, seals secrets to the chosen worker, and brings results back automatically. Without a `takt.toml`, jobs run locally as a safe default.

## How code reaches other machines

Git carries only code, held to the standard of a real commit (what `git status` offers to commit: tracked files, their uncommitted edits, and untracked non-gitignored files). Everything else travels as plain files.

1. **Snapshot.** At submit time, Takt takes HEAD if clean, or builds a throwaway commit object using a temporary `GIT_INDEX_FILE` without touching your local index, stash, or working tree, and pushes it to a bare repo on the coordinator.
2. **Ship.** The coordinator sends the commit to the chosen worker over its own SSH connection into the worker's cached repo under its OS cache directory (`~/.cache/takt` on Linux, `~/Library/Caches/takt` on macOS, `%LOCALAPPDATA%\takt` on Windows). Workers never need to reach the coordinator or GitHub.
3. **Prepare and run.** The `[prepare]` command runs once per worker per SHA-256 hash of `prepare.inputs` and is reused. Every job receives `TAKT_JOB_ID` in its environment so parallel test suites can isolate databases per job.
4. **Collect and pull.** If code changed during the job, the worker commits it and the coordinator fetches that commit. Bring it into your branch only when you ask with `takt pull <job-id>`.

Non-code files (gitignored inputs, media, screenshots, build outputs, logs) travel per job via `--input <path>` and `--artifact <path/glob>` (content-addressed and cached on the coordinator).

## Chains and automatic landing

```sh
takt run --input clip.mov -- generate            # job 41
takt run --after 41 --onto main -- bin/rails test # job 42: on 41's result; lands if green
```

- `--after <job-id>` starts a job from the earlier job's result commit on whichever machine fits best. If the predecessor fails, the chain stops.
- `--onto main` on a job means that when it passes, the coordinator automatically lands it (there is no separate `takt land` command):
  1. Fetches GitHub's `main`.
  2. Merges the job's commits onto it (if it cannot merge, reports `conflict`).
  3. If `main` has not moved since the job's tests ran, pushes directly; if it moved, reruns only `[onto.main].ci` from `takt.toml` on the merged commit (batching waiting jobs, splitting failing batches, and rerunning a failing test once on another machine to catch flakes).
  4. Pushes to GitHub, records `gh signoff` if configured, and reports `landed <sha>`.

Jobs without `--onto` never touch `main`.

## Takt secrets

Takt secrets are environment variables declared under `[secrets]` in `takt.toml`. There are no file secrets, so secret values never touch a worker's disk on Linux, macOS, or Windows.

- **Sealed to the worker.** Each worker generates an X25519 keypair (`~/.local/state/takt/worker.key`, mode `0600`) and registers its public key with the coordinator. At submit time, Takt reads each declared secret (from the submitter's environment or from a local file via `from_file`, such as `RAILS_MASTER_KEY` from `config/master.key`) and seals the map to each worker's public key using a NaCl sealed box (`golang.org/x/crypto/nacl/box`).
- **Ciphertext only on the coordinator.** The coordinator relays ciphertext in memory only and deletes it when the job ends. Neither plaintext nor ciphertext is written to SQLite, logs, status output, or MCP responses.
- **Process environment only.** The worker decrypts the sealed box in memory right before launching the job and injects the variables into the job process's environment only. If a job prints a secret value to stdout or stderr, Takt redacts it as `[REDACTED]`.
- **Trust boundary.** A job never receives a secret its `takt.toml` does not name, and a worker only receives secrets for the job it is running. Only add machines you trust as workers.
