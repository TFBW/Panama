# Panama

Panama moves bulk files between systems and keeps a record of every flow: who
publishes, who collects, why, and whether it is still happening.

**There is no server yet.** So far there is a design, and the storage it will
stand on.

- [Specification](docs/SPEC.md): what it does
- [Architecture](docs/ARCHITECTURE.md): how it is put together
- [API description](api/openapi.yaml)

## Building

You need Go 1.26 or later, and nothing else. It should work on Linux, macOS and
FreeBSD, but only Linux has been tested.

    go test ./...            # add -short to skip most of the crash test
    go test -race ./...      # this one needs a C compiler

Panama has no licence yet, so nobody else has permission to use it.
