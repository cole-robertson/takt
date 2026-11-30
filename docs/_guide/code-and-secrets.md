---
layout: default
title: Code Shipping and Secrets
nav_order: 5
description: Run jobs on any of your machines, any OS, get the results back. Git for code, files for the rest, sealed env secrets, and --after chains.
---

# Code Shipping, Chains, and Secrets

Takt is a pure job runner: run jobs on any of your machines, on any OS, and get the results back. Takt never touches your `main` branch or GitHub.

Agents only type `takt run -- <command>` (or `takt run <job>` for a job named in `takt.yml`) from where they are. Takt moves the code, runs it in the project's image, seals the project's secrets to the chosen worker, and brings results back automatically. A project with no image runs its jobs `--here` and says so.

## How code reaches other machines

Git carries only code, held to the standard of a real commit (what `git status` offers to commit: tracked files, their uncommitted edits, and untracked non-gitignored files). Everything else travels as plain files.

1. **Snapshot.** At submit time, Takt takes `HEAD` if clean, or builds a throwaway commit object using a temporary `GIT_INDEX_FILE` without touching your local index, stash, or working tree, and pushes it to a bare repo on the coordinator.
2. **Ship.** When `local` has room and fits, Takt may run the job locally for lowest latency; when `local` is busy or a job needs a remote machine's features, the coordinator sends the commit over its own SSH connection into the worker's cached repo under its OS cache directory (`~/.cache/takt` on Linux, `~/Library/Caches/takt` on macOS, `%LOCALAPPDATA%\takt` on Windows). Workers never need to reach the coordinator or GitHub.
3. **Prepare and run.** The job runs in the project's image, built once per worker and rebuilt when its Dockerfile or lockfiles change, with its compose sidecars started beside it, and the `prepare` command runs inside it before the job. Every job receives `TAKT_JOB_ID` in its environment so parallel test suites can isolate databases per job.
4. **Collect and pull.** If code changed during the job, the worker commits it and the coordinator fetches that commit. Bring it into your branch only when you ask with `takt pull <job-id>`.

Non-code files (gitignored inputs, media, screenshots, build outputs, logs) travel per job via `--input <path>` and `--artifact <path/glob>` (content-addressed and cached on the coordinator).

## Chains and landing with plain Git

```sh
takt run --input clip.mov -- generate           # job 41
takt run --after 41 -- bin/rails test           # job 42: runs on 41's result commit
takt pull 41                                    # pull code changes into your branch
```

- `--after <job-id>` starts a job from the earlier job's result commit on whichever machine fits best. If the predecessor fails, the chain stops.
- Landing stays plain Git: `takt pull <job>` if the job changed code, rebase on `main`, `takt run` the tests, `git push origin main` (if GitHub rejects because `main` moved, rebase and repeat).

## Takt secrets

Takt secrets are environment variables declared under `secrets` in [`takt.yml`](/takt-yml/) (or `[secrets]` in an older `takt.toml`), for every job or for one named job. There are no file secrets, so secret values never touch a worker's disk on Linux, macOS, or Windows.

- **Sealed to the worker.** Each worker generates an X25519 keypair (`~/.local/state/takt/worker.key`, mode `0600`) and registers its public key with the coordinator. At submit time, Takt reads each declared secret (from the submitter's environment, from a local file via `from_file` such as `RAILS_MASTER_KEY` from `config/master.key`, or a `.env`-style value such as `$(op-cache read "op://...")`) and seals the map to each worker's public key using a NaCl sealed box (`golang.org/x/crypto/nacl/box`).
- **Ciphertext only on the coordinator.** The coordinator relays ciphertext and deletes it when the job ends. Plaintext is never written anywhere, and neither plaintext nor ciphertext reaches SQLite, logs, status output, or MCP responses.
- **Across a coordinator restart.** A queued job keeps its sealed boxes, never the values: the coordinator can't open them. They sit in `~/.local/state/takt/sealed/<job>.json` (folder `0700`, file `0600`, never in the database or a log) until the job ends. If they can't be read back, the job fails with "secret ... missing after coordinator restart; resubmit".
- **Process environment only.** The worker decrypts the sealed box in memory right before launching the job and injects the variables into the job process's environment only. If a job prints a secret value to stdout or stderr, Takt redacts it as `[REDACTED]`.
- **Trust boundary.** A job never receives a secret its project's config does not name, and a worker only receives secrets for the job it is running. Only add machines you trust as workers.
