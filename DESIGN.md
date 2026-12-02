# Takt: design

How Takt schedules, in the vocabulary of Borg, Kubernetes and Nomad, is [docs/_reference/scheduling.md](docs/_reference/scheduling.md), published at [takt.now/scheduling](https://takt.now/scheduling/). What a job can touch, and how jobs are bounded on each OS: [takt.now/safety](https://takt.now/safety/).

## Reading the code

| Package | What it does |
| :--- | :--- |
| `cmd/takt` | CLI flags and dispatch |
| `internal/coord` | Coordinator: the client API (Unix socket, and HTTPS for other machines), the worker links, placement loop, retries, the installer, sleep and wake, the dashboard |
| `internal/sched` | Pure-function scheduler: filter, spread, wake, sizing, fail-fast, supersede, dedupe |
| `internal/store` | SQLite schema, jobs, machines, history, pruning |
| `internal/worker` | The worker service: probe, containers, Tart VMs, `--here` scopes, telemetry, readiness |
| `internal/link` | The worker connection: the coordinator calls commands the worker runs in its own process |
| `internal/registry` | The built-in image registry |
| `internal/container` | Finding a project's image and sidecars |
| `internal/gitship` | Working-tree snapshots and code transport |
| `internal/secrets` | Sealing and opening secrets |
| `internal/config` | `takt.yml` |
| `internal/power` | Wake-on-LAN and sleep |
| `internal/protect` | Protected agent sessions (`takt protect`, `takt agent`) |
| `internal/mcp` | The MCP server |
| `internal/install` | `takt setup`, services, the agent skill |
