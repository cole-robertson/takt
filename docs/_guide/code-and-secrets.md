---
layout: default
title: Code shipping and secrets
nav_order: 5
description: How your checkout reaches the machine that runs a job, how files come back, and how secrets are sealed to one worker.
---

# Code shipping and secrets

Agents only type `takt run -- <command>` (or `takt run <job>` for a job named in `takt.yml`) from where they are. Takt moves the code, runs it in the project's image, seals the project's secrets to the chosen worker, and brings files back. Takt never touches your branches or GitHub.

## How code reaches other machines

Git carries the code, as it would be committed: tracked files, their uncommitted edits, and untracked files that aren't gitignored. A shallow clone (`git clone --depth`) ships its working tree as one commit without history, and without the default branch; `git fetch --unshallow` there ships the history too.

1. **Snapshot.** At submit time Takt takes `HEAD` if the tree is clean, or builds a throwaway commit with a temporary index, without touching your index, stash or working tree. It pushes the commit to a bare repository on the coordinator.
2. **Ship.** The coordinator sends the commit to the chosen worker over the worker's own connection, into a cached repository on that machine. The checkout also gets your default branch as `origin/<branch>`, so `git diff origin/main` works in the job.
3. **Run.** The job runs in the project's image with its compose sidecars beside it. `prepare`, when set, runs inside the image first. Every job gets `TAKT_JOB_ID`, `TAKT_CORES` and `TAKT_MEM_MB` in its environment, so parallel suites can size themselves and keep their databases apart.
4. **Collect.** Files the job declared with `--artifact <path or glob>` (or `artifacts:` in `takt.yml`) are copied back to your working directory when it ends.

`--here` jobs skip all of this: they run in your checkout as it is.

A job can take other local repositories along, unpushed changes included: `takt run --with ../lib` ships the library the same way and checks it out beside the job's own, where it sits relative to it on your machine, so a relative path between them (a Cargo `[patch]`, an npm `file:` dependency, a `go.work`) works in the job. See [Build against another local repository](/takt-yml/#build-against-another-local-repository).

## Images

Takt builds the project's image once, on the first machine that needs it, and pushes it to the coordinator's registry. Other machines of the same architecture pull it. The tag is a hash of the Dockerfile, its lockfiles and the files it copies, so a changed lockfile means a new image. Package and build caches (cargo, Gradle, npm, pnpm, yarn, pip, uv, Go, ccache) persist in per-project volumes on each machine.

## Takt secrets

Takt secrets are environment variables declared under `secrets` in [`takt.yml`](/takt-yml/), for every job or for one named job. There are no file secrets, so secret values never touch a worker's disk.

- **Sealed to the worker.** Each worker generates an X25519 keypair (`worker.key` in Takt's state directory, mode `0600`) and registers its public key with the coordinator. At submit time, Takt reads each declared secret (from the submitter's environment, from a local file via `from_file` such as `RAILS_MASTER_KEY` from `config/master.key`, or a `.env`-style value such as `$(pass show api/key)`) and seals the map to each worker's public key using a NaCl sealed box (`golang.org/x/crypto/nacl/box`).
- **Ciphertext only on the coordinator.** The coordinator relays ciphertext and deletes it when the job ends. Plaintext is never written anywhere, and neither plaintext nor ciphertext reaches SQLite, logs, status output, or MCP responses.
- **Across a coordinator restart.** A queued job keeps its sealed boxes, never the values: the coordinator can't open them. They sit in `sealed/<job>.json` in Takt's state directory (folder `0700`, file `0600`, never in the database or a log) until the job ends. If they can't be read back, the job fails with "secret ... missing after coordinator restart; resubmit".
- **Process environment only.** The worker decrypts the sealed box in memory right before launching the job and injects the variables into the job process's environment only. If a job prints a secret value to stdout or stderr, Takt redacts it as `[REDACTED]`.
- **In a VM.** For a macOS job, the worker opens the sealed box on the Mac and passes the values into the VM's environment for that job only.
- **Trust boundary.** A job never receives a secret its project's config does not name, and a worker only receives secrets for the job it is running. Only join machines you trust.
