# Panama

Panama moves bulk files between systems and keeps a record of every flow: who
publishes, who collects, why, and whether it is still happening.

**This is an early prototype.** It can receive files, publish them and hand them
on, or share them out as jobs in a queue, and it survives being killed at any
moment. It can be managed through its API, or from a file. It supports HTTPS and
client certificates. There is no user interface yet.

- [Specification](docs/SPEC.md): what it does
- [Architecture](docs/ARCHITECTURE.md): how it is put together
- [API description](api/openapi.yaml)
- [HTTPS and certificates](docs/CERTIFICATES.md)

## Trying it

    go build ./cmd/panama
    ./panama init --data /tmp/panama --admin it/me --output admin.curlrc
    ./panama serve --data /tmp/panama

Then, in another window, set up one flow of files and an account at each end:

    ./panama apply --as admin.curlrc examples/frobnicator.yaml
    ./panama secret --as admin.curlrc isp-ops/site1 --output site1.curlrc
    ./panama secret --as admin.curlrc billing/loader --output loader.curlrc

Send a file as one, and collect it as the other:

    export PANAMA_URL=http://127.0.0.1:8480
    PANAMA_CURL=site1.curlrc client/panama.sh send README.md isp-ops/frobnicator-logs
    PANAMA_CURL=loader.curlrc client/panama.sh list isp-ops/frobnicator-logs/billing

### Work queues

A subscription with `queue: true` hands each file to only one of its subscribers.
A worker claims a file, works on it, and says when it is done:

    line=$(client/panama.sh claim GROUP/CHANNEL/SUBSCRIPTION 60 "$(hostname)")
    item=$(echo "$line" | cut -f1)
    client/panama.sh get "$item" job.dat
    ...
    client/panama.sh done "$item"

If a worker dies, its job stays claimed until something else queues it again.
`panama.sh working` shows who has what, and `panama.sh requeue` puts it back.

## Clients and settings

All you need to send and collect is `curl`; [client/panama.sh](client/panama.sh)
saves some typing. Settings are in `/tmp/panama/panama.yaml`, which explains
itself.

## Building

You need Go 1.26 or later, and nothing else. It should work on Linux, macOS and
FreeBSD, but only Linux has been tested.

    go test ./...            # add -short to skip most of the crash test
    go test -race ./...      # this one needs a C compiler
    client/test.sh           # the real program, with curl

Panama has no licence yet, so nobody else has permission to use it.
