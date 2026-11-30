<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/final/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="brand/final/logo-light.svg">
    <img alt="Takt" src="brand/final/logo-light.svg" height="40">
  </picture>
</p>

The agent-native job scheduler for your software factory. Your coding agents hand it builds and tests; it runs them on the right machine of yours, at the right time, and tells them when they're done.

One static Go binary and SQLite state. Every job runs in the project's own container or a fresh macOS VM, on the machine with the most room. Takt caps its memory, cancels doomed siblings across machines, joins identical runs, and tells the agent when it's done.

- Documentation: [takt.now](https://takt.now) (source in `docs/`)
- Design: [DESIGN.md](DESIGN.md)
- Prior art: [research/prior-art.md](research/prior-art.md)
- License: AGPL-3.0 (Copyright Carmine Paolino)

## Install

```sh
curl -fsSL https://takt.now/install | sh
```

Set up the coordinator, then join your other machines:

```sh
takt setup          # coordinator service, agent skill
takt join-command   # prints a line; run it on each machine (ssh <host> '<line>' works)
takt machines
```

Workers dial out to the coordinator over TLS; Takt uses no SSH and workers open no ports.

## Run jobs

```sh
takt run --name "myapp: tests" -- bin/test
```

The job runs in the project's own container (its `.devcontainer/` or `Dockerfile`) on whichever machine fits. Never name a machine: describe what the job needs (`--feature darwin`, `--feature cuda`, `--feature vaapi`) and Takt places it. Add `--here` only when the job needs this machine's running services (a dev server, the local database, a browser against the local app) or an attached device: it runs in your checkout on this machine while the others idle.

No config is needed. To name the jobs a project runs again and again, add an optional [`takt.yml`](https://takt.now/takt-yml/):

```yaml
jobs:
  test: { run: bin/rails test, mem: 6G }
  ios:  { run: xcodebuild test, runs-on: darwin }
```

Then `takt run test` runs it; `takt run -- <command>` still runs anything.

## Build from source

```sh
script/check   # gofmt, vet and build for Linux, macOS and Windows, then go test
CGO_ENABLED=0 go build -o ~/.local/bin/takt ./cmd/takt
```
