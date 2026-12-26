# Collecting files

You need a **subscription** to a channel. If the channel is open, you can make your own on its page.
Otherwise, whoever manages the channel makes it for you. Nobody is told by Panama that they
have a subscription, so ask.

## In a browser

1. **Files** at the top of the page lists what is waiting for you, and so does the first page.
2. Open the subscription. Each file has a link to download it.
3. Download the files that you want. **They stay on the list,** because Panama cannot see
   whether they arrived whole.
4. Under "Say that you have them", choose the files that you saved, or drop them there. Your
   browser checks each one without sending it anywhere. If it is whole, it leaves the list.

If a file is not the same as the one that was sent, it says so. Download it again.

## From a script

**The page of each subscription has these commands with the right names in them,** under
"Commands for a script". You need `curl`, and a secret, which is in a file such as
`lab-eli.curlrc`. [Accounts](accounts.md#secrets) says how to get one.

First, say where the server is and who you are, and get the script:

```sh setup
export PANAMA_URL=http://panama.example:8480
export PANAMA_CURL=lab-eli.curlrc
curl -sS -K "$PANAMA_CURL" -O "$PANAMA_URL/files/panama.sh"
```

Then collect whatever is waiting:

```sh collect
sh panama.sh list lab/results/eli |
while read -r id fingerprint time publisher name; do
  saved=$(sh panama.sh fetch lab/results/eli "$id" "$id.$name") &&
  # Do whatever you do with "$id.$name" here, and end that line with &&
  sh panama.sh ack lab/results/eli "$id" "$saved"
done
```

- `fetch` prints the fingerprint of the file as it was saved, and `ack` sends that back. If the
  file did not arrive whole, Panama refuses, and the file stays on the list.
- **Confirm a file only once you are finished with it.** If the script dies before that, it gets
  the same file again next time.
- The ID is part of the name that it saves, because two files can have the same name.
- Run it as often as you like, from `cron` for example. If nothing is waiting, it does nothing.

### With curl alone

```sh collect-curl
messages=$PANAMA_URL/v1/lab/results/subscriptions/eli/messages
curl -fsS -K "$PANAMA_CURL" "$messages" |
while read -r id fingerprint time publisher name; do
  file=$id.$name
  curl -fsS -K "$PANAMA_CURL" -o "$file" "$messages/$id/content" &&
  saved=sha256-$(sha256sum <"$file" | cut -d' ' -f1)-$(wc -c <"$file" | tr -d ' ') &&
  # Do whatever you do with "$file" here, and end that line with &&
  curl -fsS -K "$PANAMA_CURL" -X POST "$messages/$id/ack?fingerprint=$saved"
done
```

Work out `saved` from the file, as here. Copying `fingerprint` from the list would only prove that
the list arrived. Without `sha256sum`, use `openssl dgst -sha256 -r`.

To wait for files instead of asking again and again, add `?wait=60` to the address of the list. The
reply comes as soon as there is a file, or after 60 seconds.

## Sharing work

A subscription can be a **queue.** Then several workers share the files, and each file goes to only
one of them. A worker claims a file, does the work, and says when it is done:

```sh queue
while line=$(sh panama.sh claim lab/jobs/workers 60 "$(hostname)") && [ -n "$line" ]; do
  item=$(printf '%s\n' "$line" | cut -f1)
  sh panama.sh get "$item" job.dat >fingerprint &&
  # Do the work on job.dat here, and end that line with &&
  sh panama.sh done "$item" "$(cat fingerprint)"
done
```

This stops when nothing has arrived for 60 seconds.

- **If a worker dies, its file stays claimed.** Panama cannot tell a dead worker from a slow one. The
  page of the queue shows who has what, and since when. "Put it back" there, or
  `panama.sh requeue`, gives the file to whoever asks next.
- All the workers can use the same account. What comes after the 60 is only a label, to show which is which.

## Only looking

If you would like to see the files, and nothing goes wrong when you do not, ask for a
**courtesy** subscription. It shows what the channel has at the moment. There is nothing to
confirm, no file is kept for you, and nobody asks you why you have stopped.

Panama does not remember which files you have had. A script that wants only what is new remembers
the last one by itself:

```sh look
last=$(cat last.txt 2>/dev/null) || :
sh panama.sh list lab/results/look "$last" |
while read -r id fingerprint time publisher name; do
  sh panama.sh fetch lab/results/look "$id" "$id.$name" >/dev/null && echo "$id" >last.txt || break
done
```

## Questions

**Why are the older files not there?** A subscription is owed only what is published after it was
made, unless it was made with a backlog. That cannot be changed later, so ask for a new
subscription that has one.

**How long do I have?** The page of the subscription says until when the oldest file is safe. After
that, it can go when its space is needed. If somebody asks you about files that are late, tell them
what is wrong: they can have the files kept, or stop asking for a while.

**Can two of us collect?** Yes, but think about how. If you share a subscription, a file is gone for
both as soon as one of you confirms it. If each of you needs every file, each needs a subscription.

**What if I do not need the files any more?** End the subscription, on its page. Then nobody keeps
files for you, or wonders why you have stopped.
