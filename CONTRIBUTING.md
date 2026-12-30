# Contributing

Issues and small pull requests are welcome. This is a personal project: an answer may take a while.

## Test

You need Go 1.23 or newer, Node 22.18 or newer (for the extension tests, skipped without Node), bash and
shellcheck.

```sh
gofmt -l .
go vet ./...
go test ./...
shellcheck docker/install-docker.sh install.sh
```

The tests use fake `/proc` and `/sys` trees, a temporary HOME and fake `systemctl`, `docker` and `dockerd`.
Nothing touches your system, and nothing needs root. On a slower machine, `go test -p 2 ./...`.

## Rules of the code

- Go standard library only, one static binary, and one TypeScript extension for pi.
- Every limit comes from the machine when asked; nothing is written for one laptop.
- A change of behaviour comes with a test that failed before it.
- It fails open, and the service writes nothing to disk on a regular basis.
