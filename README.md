# Panama

Panama moves bulk files between systems and keeps a record of every flow: who
publishes, who collects, why, and whether it is still happening.

**This is an early prototype.** It can receive files, publish them and hand them
on, and it survives being killed at any moment. It cannot yet be managed, except
by a command that sets up an example, and there is no user interface.

- [Specification](docs/SPEC.md): what it does
- [Architecture](docs/ARCHITECTURE.md): how it is put together
- [API description](api/openapi.yaml)

## Trying it

    go build ./cmd/panama
    ./panama example --data /tmp/panama-example
    ./panama serve --data /tmp/panama-example

The second command explains what to do next. All you need to use the server is
`curl`; [client/panama.sh](client/panama.sh) saves some typing.

## Building

You need Go 1.26 or later, and nothing else. It should work on Linux, macOS and
FreeBSD, but only Linux has been tested.

    go test ./...            # add -short to skip most of the crash test
    go test -race ./...      # this one needs a C compiler
    client/test.sh           # the real program, with curl

Panama has no licence yet, so nobody else has permission to use it.
