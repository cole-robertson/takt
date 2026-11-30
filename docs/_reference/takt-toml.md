---
layout: default
title: takt.toml Reference
nav_order: 5
description: The few lines a project's takt.toml may hold, and how Takt picks a job's container.
---

# `takt.toml` Reference

New projects use [`takt.yml`](/takt-yml/), which also names jobs (`takt run test`). Existing `takt.toml` files keep working unchanged; beside a `takt.yml`, they fill in what it leaves out.

Most projects need no `takt.toml`. Linux jobs run in the project's own container, which Takt finds by itself:

1. `.devcontainer/devcontainer.json` (or `.devcontainer.json`): its `image`, its `build` (`dockerfile`, `context`, `target`, `args`), or its `dockerComposeFile` and `service`, whose other services (or `runServices`) start beside the job as sidecars.
2. A root `Dockerfile` (or `Containerfile`).

Takt builds the image once, on the first machine that needs it, tagged with a hash of the Dockerfile, its lockfiles and the files it copies, and pushes it to the coordinator's registry; other machines of the same architecture pull it. A change to those files means a new image. The checkout is mounted at its own path; package and build caches (cargo registry, Gradle, npm, pnpm, yarn, pip, uv, Go, ccache) persist per project in Takt's cache directory, with one Rust target directory per project; when the image changes, every build script runs again, so stale results from the old image's system libraries never carry over. A job that names no `--mem` starts at 2 GB and then sizes from its kind's history, which only passing runs, memory-cap kills and failures that ran at least 10 seconds teach. Each job gets its memory cap, a CPU weight from its cores, and the GPU when it asks for one.

Jobs that need macOS or Xcode (`darwin`, `xcode`) run in a fresh macOS VM instead, and jobs that need `windows` in a fresh Windows VM on a KVM host. A project with no image, or a directory outside git, runs its jobs `--here`: on the submitting machine, in the checkout as it is, in one systemd scope capped at the job's memory. Takt says so when it does; add a Dockerfile with the project's tools to run them on any machine. A Windows job outside git is refused: it needs a checkout to copy into its VM.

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
| `[prepare]` | A setup command (`command`) run before each job, where the job runs: inside the project's image or inside the macOS VM, never in a Windows VM (it is a POSIX command). A failing prepare fails the job. |

`requires` and `[prepare]`'s `inputs` described jobs on a machine's host, which Takt no longer runs: files that still set them keep working, and the keys are ignored. Any other key Takt doesn't read is named in one line when a job is submitted, never an error.

Every job's checkout also has the submitter's default branch as `origin/<branch>` (from `origin/HEAD`, else `origin/main` or `origin/master`), so tools that compare against it work: `undercover`, `git diff origin/main`, changed-files linters.
