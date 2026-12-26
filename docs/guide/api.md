# Using the API

The browser has no abilities of its own. All that it does, it does with this API, so your program can do it too.
The [reference](../../api/openapi.yaml) has every operation. The same is at `/files/openapi.yaml`, for tools that read
OpenAPI.

## Two ports

Port 8480 has what is needed for sending and collecting files. Port 8481 has everything. Your server may use
others.

## Saying who you are

Give your account and a [secret](accounts.md#secrets) with every request, as HTTP Basic authentication. With `curl`, that is
`-K lab-eli.curlrc`. There is no need to sign in first.

## Text or JSON

Replies are plain text, with a tab between fields, so that a shell can read them. Ask for JSON with
`Accept: application/json`. Everything about records, such as channels and accounts, is always JSON.

```sh formats
curl -sS -K lab-eli.curlrc http://panama.example:8480/v1/~
curl -sS -K lab-eli.curlrc -H 'Accept: application/json' http://panama.example:8480/v1/~
```

## Addresses

| Begins with | Is about |
|---|---|
| `/v1/~/` | You: your staging area, your work, your subscriptions |
| `/v1/lab/results/` | A channel, and what belongs to it |
| `/v1/lab/-/` | A group |
| `/v1/-/` | The server |
| `/v1/-/util/` | Small things that save scripts some trouble |

No name can begin with `~` or `-`, so these never collide with anything.

## Making and changing records

`POST` to a list makes something. `PATCH` changes it, and needs only what is to be different. So that you cannot undo what
somebody else has just done, `PATCH` also needs the `ETag` that you got with the record:

```sh change
record=http://panama.example:8481/v1/lab/results
tag=$(curl -sS -K admin.curlrc -o record.json -D - "$record" | tr -d '\r' | sed -n 's/^[Ee][Tt]ag: //p')
curl -sS -K admin.curlrc -X PATCH -H "If-Match: $tag" --json '{"content": "CSV, one line for each measurement"}' "$record"
```

`--json` needs `curl` 7.82. Before that, it is `-H 'Content-Type: application/json' -d`.

A long list comes in parts. If `next` in a reply is not null, ask again with `?after=` and that.

## Waiting for something

Add `?wait=60` when you list what a subscription is owed, claim work, or follow the [events](../../api/openapi.yaml#followServerEvents).
The reply comes as soon as there is something, or after 60 seconds with nothing. That is quicker than asking
every minute, and less work for everybody.

## When it says no

A refusal says why, in words that you can show to somebody. If you ask for JSON, it has a `message`, a `code` for
programs, which does not change, and the `field` that is wrong, if it is about one.

| Status | Means | Try again? |
|---|---|---|
| `400`, `422` | Something is wrong with the request, or the file is not what you said | No, not without changing it |
| `401`, `403` | You are not known, or cannot do this | No |
| `404` | It is not there | No |
| `409` | It is not possible as things are now, such as because it was published already, under another name | Look at the message |
| `410` | The channel is closed, the publisher or subscription has ended, or the file is gone | No |
| `428` | You are changing a record, and did not send its `ETag` | Yes, with it |
| `412` | Somebody else has changed the record | Yes, after you have read it again |
| `413` | Too large | No |
| `429` | Too many tries | Yes, after `Retry-After` seconds |
| `503`, `507` | The file is damaged, or the disk is full | Yes, later |
| No reply at all | The network, most likely | **Yes. Sending, publishing, fetching and confirming are safe to repeat.** A claim may have worked, so first [see what is yours](../../api/openapi.yaml#listClaimed) |
