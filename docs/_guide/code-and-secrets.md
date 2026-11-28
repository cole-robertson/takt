---
layout: default
title: Code Shipping and Secrets
nav_order: 5
description: How Takt ships code both ways over Git, moves non-code inputs and artifacts, and seals environment secrets to each worker.
---

# Code Shipping and Secrets

Agents only type `takt run -- <command>` from their working directory. When a repository has a `takt.toml` at its root, Takt moves the code, prepares the worker once per lockfile hash, seals secrets to the chosen worker, and brings results back automatically. Without a `takt.toml`, jobs run locally as a safe default.

## How code reaches other machines

Git carries code, and only code, held to the standard of a real commit (what `git status` offers to commit: tracked files, their uncommitted edits, and untracked non-gitignored files).

1. **Snapshot.** At submit time, Takt builds a throwaway commit object using a temporary `GIT_INDEX_FILE` (`git read-tree`, `git add -A`, `git write-tree`, `git commit-tree`) without touching your local index, stash, or working tree, and pushes it to a bare repo on the coordinator (`~/.local/state/takt/repos/<repo>.git`). Unpushed branches and private repos need no GitHub credentials on workers.
2. **Ship.** The coordinator streams a git bundle over its existing SSH connection into the worker's cached mirror under the OS cache directory (`~/.cache/takt` on Linux, `~/Library/Caches/takt` on macOS, `%LOCALAPPDATA%\takt` on Windows) and checks out a clean worktree for the job.
3. **Prepare.** The `prepare` command in `takt.toml` runs once per worker per SHA-256 hash of `prepare_inputs` (lockfiles such as `Gemfile.lock` and `package-lock.json`) and is reused on subsequent jobs.
4. **Pull results back.** If a job edits or generates non-gitignored code (recorded cassettes, regenerated files, formatter fixes), the worker commits those changes back onto the job's result ref and Takt prints the result commit SHA. Apply it to your branch only when you want it with `takt pull <job-id>`.

Non-code files (gitignored inputs, media, screenshots, build outputs, logs) never enter Git. Pass them per job with `--input <path>` and `--artifact <path/glob>` (or the matching fields on MCP `submit`); Takt caches them by content hash on the coordinator and transfers them over the same SSH connection.

## Takt secrets

Takt secrets are environment variables declared under `[secrets]` in `takt.toml`. There are no file secrets, so secret values never touch a worker's disk on Linux, macOS, or Windows.

- **Sealed to the worker.** Each worker generates an X25519 keypair (`~/.local/state/takt/worker.key`, mode `0600`) and registers its public key with the coordinator. At submit time, Takt reads each declared secret (from the submitter's environment or from a local file via `from_file`, such as `RAILS_MASTER_KEY` from `config/master.key`) and seals the map to each worker's public key using a NaCl sealed box (`golang.org/x/crypto/nacl/box`).
- **Ciphertext only on the coordinator.** The coordinator relays ciphertext in memory only and deletes it when the job ends. Neither plaintext nor ciphertext is written to SQLite, logs, status output, or MCP responses.
- **Process environment only.** The worker decrypts the sealed box in memory right before launching the job and injects the variables into the job process's environment only. If a job prints a secret value to stdout or stderr, Takt redacts it as `[REDACTED]`.
- **Trust boundary.** A job never receives a secret its `takt.toml` does not name, and a worker only receives secrets for the job it is running. Only add machines you trust as workers.

## Built-in landing queue (`takt land`)

`takt land` replaces standalone merge-queue scripts. It validates signed, linear commits with no forbidden trailers, batches waiting branches onto `origin/<branch>`, runs the `[[ci.halves]]` declared in `takt.toml` at `ship` priority with `fail_fast` across every fitting machine, splits failing batches to isolate the broken branch, reruns a single failing half once on another machine to filter flaky tests, pushes green commits to `main`, and records the `gh signoff` commit status.
