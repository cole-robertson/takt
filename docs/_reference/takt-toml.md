---
layout: default
title: takt.toml Reference
nav_order: 4
description: Project-only configuration schema for Takt prepare, services, sealed secrets, and --onto landing.
---

# `takt.toml` Reference

`takt.toml` lives at the root of a git repository and describes the project only. Per-job inputs and artifacts come with the job (`--input`, `--artifact`).

```toml
[prepare]
command = "bin/setup --skip-server"
inputs  = ["Gemfile.lock", "package-lock.json", ".tool-versions"]

[services]
postgres = "17"

[secrets]
RAILS_MASTER_KEY = { from_file = "config/master.key" }

[onto.main]
ci = "bin/ci"
signoff = true
```

## Sections

| Section | Keys | Description |
| :--- | :--- | :--- |
| `[prepare]` | `command`, `inputs` | One-time per-worker setup command keyed by the SHA-256 hash of `inputs` (lockfiles, tool versions). |
| `[services]` | `<name> = "<version>"` | Services required by jobs in this project (e.g. `postgres`, `chrome`). Probed on workers like features. |
| `[secrets]` | `<ENV> = { from_env = "..." }` or `{ from_file = "..." }` | Environment-variable secrets read at submit time, sealed to each worker's public key, and injected only into the job's process environment. |
| `[onto.<branch>]` | `ci`, `signoff` | Configures automatic landing for jobs submitted with `--onto <branch>`: the CI command rerun only if `<branch>` moved since the job's tests ran, and whether to run `gh signoff` after push. |
