# Moving and copying servers and channels

| You want to | Use |
|---|---|
| Keep a copy of a server's records, or rebuild a server | `panama dump` and `panama restore` |
| Move one channel to another server | `panama export`, `panama import` and `panama fill` |

None of these copies the files that people sent, except for `fill`, which copies those that somebody is still waiting for.

## A whole server

```sh dump
panama dump --data /srv/panama --output panama-2026-12-25.dump
```

This is safe while the server runs. The result is a compressed `tar` file of the database, as it was at one moment, and `panama.yaml`. **It holds the hashes of every secret, and records what everyone sends to whom,** so only you can read it, and it should stay that way. It does not hold the keys and certificates that `panama.yaml` mentions.

To make a server of it:

```sh restore
panama restore --data /srv/panama2 panama-2026-12-25.dump
cp -a /srv/panama/files /srv/panama2/files     # if you still have them
$EDITOR /srv/panama2/panama.yaml               # addresses, and paths of certificates
panama serve --data /srv/panama2
```

The first time that it starts, it finds out which files it has. The log says how many are missing. Messages whose files are missing stay owed, and subscribers get `503` for them until somebody sends the file again. That can be the publisher, by an ordinary upload, or an administrator:

```sh elsewhere
curl -K admin.curlrc -T FILE http://127.0.0.1:8481/v1/GROUP/CHANNEL/messages/MESSAGE/content
```

What to expect of an old dump:

- **Whatever happened since the dump is unknown to the new server.** Files that were acknowledged since are offered again. Messages that were published since are gone.
- **Files that arrived since the dump are deleted,** because nothing refers to them. Copy the files rather than moving them, until you are sure.
- For a backup of both, **dump first, then copy the files.** Any file that was deleted between the two shows as missing. In the other order, files that arrived in between would be missing too.
- If the dump is more than a day old, the server sees that time has jumped. It then goes by the time of the dump when it decides what to delete, until you accept the clock: `curl -K admin.curlrc -X POST http://127.0.0.1:8481/v1/-/clock/accept`. If you do nothing, it accepts it by itself after 72 hours.
- Never let both servers serve the same clients. Each would think that it is the only one.

## One channel

There is a moment when clients must switch to the new address. Nothing here hides that. What this makes sure of is that **no file is lost, and that everyone is told.**

You need an administrator's account on both servers. The examples call the servers `old` and `new`, and use the management port of each.

**1. Say so in advance.** Subscribers see the notice whenever they collect.

```yaml deprecated.yaml
groups: {isp-ops: {channels: {frobnicator-logs: {stage: deprecated, notice: "Moving to https://new:8480 on 1 March"}}}}
```

```sh deprecate
panama apply --server http://old:8481 --as old.curlrc deprecated.yaml
```

**2. Close it** in the same way, with `stage: closed`. Publishers now get `410`, and must hold what they have. Subscribers can still collect what is there.

**3. Choose whether to wait.**

- **Let it drain** if you can. When `/v1/GROUP/CHANNEL/impact` shows that nobody has a backlog, there are no files to move, and nobody will get anything twice. Step 5 then has nothing to do.
- **Otherwise carry on at once.** What is still owed moves too. If somebody collects a file from the old server after step 4, the new one will offer it again. A courtesy subscription moves as well, but at first it has only those files to show, because the others stay behind.

**4. Copy the records.**

```sh move
panama export --server http://old:8481 --as old.curlrc isp-ops/frobnicator-logs --credentials --output logs.json
panama import --server http://new:8481 --as new.curlrc logs.json --dry-run
panama import --server http://new:8481 --as new.curlrc logs.json
```

- **Read what `--dry-run` says about accounts that are there already.** They are assumed to be the same party, and will get the same access to this channel. If they are not, rename one of them first.
- `--credentials` lets accounts that are new there keep their secrets and certificates. The dump then holds the hashes of those secrets, so treat it as private. Without this option, issue new secrets with `panama secret`. Accounts that are there already keep the credentials that they have there.
- For certificates issued by a CA, the new server's `panama.yaml` must have the same CA under the same name.
- `--messages all` includes the whole history. The default is only what is still owed, and `--messages none` leaves out even that.
- `--name GROUP/CHANNEL` gives it another name. Everyone's scripts then need to change.
- Passwords are never copied. Give people new ones with `panama password`.
- Roles are not copied. Work that somebody had claimed waits to be claimed again.

**5. Copy the files that are still owed.**

```sh fill
panama fill --server http://new:8481 --as new.curlrc isp-ops/frobnicator-logs --from http://old:8481 --from-as old.curlrc
```

If this is interrupted, run it again: it copies only what is still missing. A file that was interrupted starts again from its beginning. The files keep their deadlines.

**6. Open it on the new server,** with `stage: active` and `notice: ""`. The copy is closed until then, because the original was.

**7. Archive it on the old server,** with `stage: archived` and a notice that gives the new address. From then on, everyone who tries the old one is told where to go. **This takes everything off the subscribers' lists there,** so do it only once step 5 reports no failures. The files themselves stay on the old server's disk until `min_days` is over and their space is needed; to let go of them sooner, set `min_days: 0`.

If something goes wrong before step 7, open the channel on the old server again. Nothing there has changed.

### Copying a channel within a server

The records can be copied under another name, with `--messages none`. Messages cannot, because each belongs to one channel.

## Dumps of channels

`panama export` writes JSON, which is meant to be read. A server refuses a dump of a version that it does not know, and any field that it does not know, rather than ignore it. It either restores all of a dump, or none. Everything else that the server has to write waits meanwhile: about 6 seconds for 100,000 messages.

The dump of a whole server contains its database, which other versions of Panama may not understand. **While Panama is a prototype, expect that to happen.** `panama export` is then the way to carry channels from one version to another, for as long as the format of its dump stays the same.
