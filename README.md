# Panama

Panama moves bulk files between systems and keeps a record of every flow: who
publishes, who collects, why, and whether it is still happening.

**This is an early prototype.** It can receive files, publish them and hand them
on, or share them out as jobs in a queue, and it survives being killed at any
moment. It can be managed through its API, or from a file. It supports HTTPS and
client certificates. It notices when somebody stops publishing or collecting, and
helps you to find out why. People can do all of this with a browser.

- [Guide](docs/guide/index.md): how to use it, and how to run a server. The browser has this too, under "Help"
- [Specification](docs/SPEC.md): what it does, and why
- [Architecture](docs/ARCHITECTURE.md): how it is put together
- [API description](api/openapi.yaml)
- [Roadmap](docs/ROADMAP.md): what exists, and what might
- [Acceptance test plan](docs/ACCEPTANCE.md)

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

### Without secrets

On a network that is itself the security, such as a render farm's, machines can
simply say who they are. An account's record lists where that is believed:

    believed_from: [10.1.2.17-10.1.2.56, "2001:db8:5::/64", 10.1.2.3 via 10.0.0.1]

Each node then needs only a file that says `header = "Panama-Account: farm/worker"`,
which is no secret. Whatever has one of those addresses can pass for the account,
so this is never for administrators or people. `examples/render-farm.yaml` sets up
such a farm. The last form is for what a proxy passes on: see
[proxies](docs/guide/proxies.md) first, because not every proxy can be relied on.

### Bringing things to an end

    m=http://127.0.0.1:8481/v1/isp-ops/frobnicator-logs
    curl -K site1.curlrc $m/messages                                  # what was sent, and to whom
    curl -K site1.curlrc $m/messages/ID/withdraw --json '{"reason": "Wrong month"}'
    curl -K loader.curlrc $m/subscriptions/billing/end --json '{"reason": "Replaced"}'

A channel's `stage` can be `active`, `deprecated` (with a `notice` to its users),
`closed` or `archived`. Nothing is ever deleted from the record when it ends.

### Noticing silence

A subscription is `late` when a file has waited for half as long as its channel
promises to keep files, or for as long as `alert_after_days` says. A publisher is overdue if it
sends nothing for longer than its `expected_gap_hours`. On the management port:

    curl -K admin.curlrc $m/impact                            # who is affected?
    curl -K admin.curlrc $m/subscriptions/billing/follow-up   # whom to ask, and what
    curl -K admin.curlrc $m/subscriptions/billing/notes

Metrics for Prometheus are at `http://127.0.0.1:8482/metrics`, and
[docs/guide/metrics.md](docs/guide/metrics.md) says how best to collect them, and what alerts to set.

### In a browser

    ./panama password --data /tmp/panama it/me      # a temporary password

Then open http://127.0.0.1:8481/ and sign in as `it/me`. The first page says what needs attention.
Channels, accounts and everything else that has a record can be created and changed there too.
People can also publish files there, by dropping them on a channel's page, and collect them.
Other people start at "Help", which needs no password.

### Who did what

    curl -K admin.curlrc http://127.0.0.1:8481/v1/-/audit
    curl -K admin.curlrc 'http://127.0.0.1:8481/v1/-/events?after=latest'   # then follow "next", with wait=60

### Copies

    ./panama dump --data /tmp/panama --output panama.dump      # all the records, while it runs
    ./panama restore --data /tmp/panama2 panama.dump           # another server with the same records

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
    python3 test/guide.py    # the commands in the guide
    test/proxies.sh          # behind real proxies
    test/gateway.sh          # a gateway for people without an account, with nginx
    python3 test/conformance.py   # the server, against the specification alone
    python3 test/browser.py  # the browser UI, with Playwright and Chrome

Panama has no licence yet, so nobody else has permission to use it.
