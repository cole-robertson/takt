# Takt

The agent-native job scheduler for your software factory. Your coding agents hand it builds and tests; it runs them on the right machine of yours, at the right time, and tells them when they're done.

One static Go binary, SSH only, SQLite state: Takt enforces native memory and CPU limits, cancels doomed siblings across machines, deduplicates identical runs, and pushes results back.

- Documentation: [takt.now](https://takt.now) (source in `docs/`)
- Design: [DESIGN.md](DESIGN.md)
- Prior art: [research/prior-art.md](research/prior-art.md)
- License: MIT (Copyright Carmine Paolino)

## Install

```sh
curl -fsSL https://takt.now/install | sh
```

Add reachable SSH machines:

```sh
takt add --name mac-mini carmines-mac-mini.local
takt add --name zenbook --deny-features browser zenbook.local
takt machines
```

## Build from source

```sh
go test ./...
CGO_ENABLED=0 go build -o ~/.local/bin/takt ./cmd/takt
```
