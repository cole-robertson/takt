# Contributing

## Build and check

```sh
script/check   # gofmt, vet and build for Linux, macOS and Windows, then go test
CGO_ENABLED=0 go build -o ~/.local/bin/takt ./cmd/takt
```

Run the check through Takt when Takt is running: `takt run --here -- script/check`.

## Release

[PACKAGING.md](PACKAGING.md) has the release steps, signing and the packages.
