---
layout: default
title: takt.toml Reference
nav_order: 4
description: Minimal project-only configuration for Takt worker preparation and sealed environment secrets.
---

# `takt.toml` Reference

`takt.toml` lives at the root of a git repository and describes the project only. It has two sections: `[prepare]` and `[secrets]`. Per-job inputs and artifacts come with the job (`--input`, `--artifact`).

```toml
[prepare]
command = "bin/setup --skip-server"
inputs  = ["Gemfile.lock", "package-lock.json", ".mise.toml"]

[secrets]
RAILS_MASTER_KEY = { from_file = "config/master.key" }
```

## Sections

| Section | Keys | Description |
| :--- | :--- | :--- |
| `[prepare]` | `command`, `inputs` | Plain shell command run once per worker per SHA-256 hash of `inputs` (lockfiles, tool versions) to install dependencies and prepare any services the project needs. |
| `[secrets]` | `<ENV> = { from_env = "..." }` or `{ from_file = "..." }` | Environment-variable secrets read on the submitter machine, sealed to each worker's X25519 public key, and injected only into the job's process environment. |
