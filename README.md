# Panama

Panama moves bulk files between systems and keeps a record of every flow: who
publishes, who collects, why, and whether it is still happening.

**There is no server yet.** So far there is a design, and the storage it will
stand on.

- [Specification](docs/SPEC.md): what it does
- [Architecture](docs/ARCHITECTURE.md): how it is put together
- [API description](api/openapi.yaml)

## Building

You need Go 1.25 or later and a C compiler, because SQLite is written in C.
Linux and macOS should both work; only Linux has been tested.

    go test ./...            # add -short to skip most of the crash test
    go test -race ./...

Panama has no licence yet, so nobody else has permission to use it.
