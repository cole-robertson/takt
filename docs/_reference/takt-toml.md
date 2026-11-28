---
layout: default
title: takt.toml Reference
nav_order: 4
description: Project-only configuration schema for Takt code shipping, preparation, services, sealed secrets, and takt land.
---

# `takt.toml` Reference

`takt.toml` lives at the root of a git repository and describes the project only. Per-job inputs and artifacts are passed on the CLI (`--input`, `--artifact`) or MCP `submit`, never in `takt.toml`.

```toml
prepare = "bundle check || bundle install && npm ci --silent"
prepare_inputs = ["Gemfile.lock", "package-lock.json", ".mise.toml"]
services = ["postgres"]

[secrets]
RAILS_MASTER_KEY = { from_file = "config/master.key" }
STRIPE_TEST_KEY = { from_env = "STRIPE_TEST_KEY" }

[land]
branch = "main"
signoff = true
commit_signers = ".kamal/commit-signers"

[[ci.halves]]
name = "rest"
command = "CI_PART=rest bin/ci"
cores = 8
mem = "8G"
services = ["postgres"]

[[ci.halves]]
name = "system"
command = "CI_PART=system bin/ci"
cores = 8
mem = "14G"
services = ["postgres", "chrome"]
features = ["browser"]
```

## Keys

| Key | Type | Description |
| :--- | :--- | :--- |
| `prepare` | string | Command run once per worker per hash of `prepare_inputs` to install dependencies and prepare the checkout. |
| `prepare_inputs` | array of strings | Repository-relative files whose contents (plus `prepare`) determine whether a worker's prepared environment can be reused. |
| `services` | array of strings | Services required by all jobs in this project (e.g. `postgres`, `chrome`). Probed on workers like features. |
| `[secrets]` | table | Environment-variable secrets sealed to each worker's public key. Each entry sets either `from_env = "VAR"` or `from_file = "path/in/repo"`. |
| `[land]` | table | Configures `takt land`: target `branch` (default `main`), `signoff` (`gh signoff`), and `commit_signers` path. |
| `[[ci.halves]]` | array of tables | Parallel CI halves submitted by `takt land` at `ship` priority with `fail_fast = true`: `name`, `command`, `cores`, `mem`, `services`, `features`. |
