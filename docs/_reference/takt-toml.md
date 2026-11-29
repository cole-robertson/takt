---
layout: default
title: takt.toml Reference
nav_order: 4
description: The few lines a project's takt.toml may hold, and how Takt picks a job's container.
---

# `takt.toml` Reference

Most projects need no `takt.toml`. Linux jobs run in the project's own container, which Takt finds by itself:

1. `.devcontainer/devcontainer.json` (or `.devcontainer.json`): its `image`, its `build` (`dockerfile`, `context`, `target`, `args`), or its `dockerComposeFile` and `service`, whose other services (or `runServices`) start beside the job as sidecars.
2. A root `Dockerfile` (or `Containerfile`).

Takt builds the image once per machine, named after the project and a hash of the Dockerfile, its lockfiles and the files it copies, and rebuilds only when those change. The checkout is mounted at its own path; package and build caches (cargo registry, Gradle, npm, pnpm, yarn, pip, uv, Go, ccache) persist in per-project volumes, and a Rust target directory per image, so a new image never reuses stale build output. A job that names no `--mem` starts at 2 GB and then sizes from its kind's history, which only passing runs, memory-cap kills and failures that ran at least 10 seconds teach. Each job gets its memory cap, a CPU weight from its cores, and the GPU when it asks for one.

Jobs that need macOS or Xcode (`darwin`, `xcode`), Windows, this machine's services (`local`), or `--host` run on the host instead.

## Keys

```toml
# Only when detection is ambiguous, one of:
dockerfile = "ci/Dockerfile"
# image = "ruby:3.4"

[secrets]
RAILS_MASTER_KEY = { from_file = "config/master.key" }
```

| Key | Description |
| :--- | :--- |
| `dockerfile` | Build jobs' image from this Dockerfile (context: the repository root). Wins over detection. |
| `image` | Run jobs in this image. Wins over detection. |
| `[secrets]` | `<ENV> = { from_env = "..." }` or `{ from_file = "..." }`: read on the submitting machine, sealed to the worker's key, and given only to the job's environment. |
| `requires`, `[prepare]` | Host mode only: tools a machine must have, and a setup command run once per machine per hash of its `inputs`. A project with these and only a root Dockerfile stays on the host until it drops them. |
