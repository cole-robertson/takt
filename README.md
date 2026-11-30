<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/final/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="brand/final/logo-light.svg">
    <img alt="Takt" src="brand/final/logo-light.svg" height="40">
  </picture>
</p>

The agent-native job scheduler for your software factory. Your coding agents hand it builds and tests; it runs them on the right machine of yours, at the right time, and tells them when they're done.

One static Go binary, SSH only, SQLite state: Takt enforces native memory and CPU limits, cancels doomed siblings across machines, deduplicates identical runs, and pushes results back.

- Documentation: [takt.now](https://takt.now) (source in `docs/`)
- Design: [DESIGN.md](DESIGN.md)
- Prior art: [research/prior-art.md](research/prior-art.md)
- License: AGPL-3.0 (Copyright Carmine Paolino)

## Install

```sh
curl -fsSL https://takt.now/install | sh
```

Add reachable SSH machines:

```sh
takt add --name mac-mini mac-mini.local
takt add --name laptop --deny-features browser laptop.local
takt machines
```

## Run jobs

```sh
takt run --name "myapp: tests" -- bin/test
```

The job runs in the project's own container (its `.devcontainer/` or `Dockerfile`) on whichever machine fits. Never name a machine: describe what the job needs (`--feature darwin`, `--feature gpu`) and Takt places it. Add `--here` only when the job needs this machine's running services (a dev server, the local database, a browser against the local app) or an attached device: it runs in your checkout on this machine while the others idle.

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
