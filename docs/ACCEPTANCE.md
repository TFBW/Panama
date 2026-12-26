# Acceptance test plan

**Status: proposed, 2026-12-26.** This is for finding out whether Panama does what it is
meant to, in your hands and on your machines. The automated tests already show that
the parts do what was expected of them. They cannot show that the right things were
expected, and they have only ever run on one Linux machine.

**Every command in the `sh` blocks below has been run,** in order, with the server and the client on one
machine, and did what it says here. Everything else is only instructions, and has not been tried as written.

| Stage | Finds out | Needs |
|---|---|---|
| 1. On paper | whether the things that are hard to change are right | A reader |
| 2. The mechanisms | whether each thing that you decided works, and feels right | Two machines, or one |
| 3. Your environment | what breaks on systems that have never been tried | Old machines, IPv6, other browsers |
| 4. People | whether somebody new can use it | Somebody new |
| 5. A pilot | whether it works when nobody is paying attention | One real flow, for a month |

Do them in that order: stage 1 can change what the others test.

**Write down** for each test: passed, failed, or *works, but should be different*. The last is
the most useful, and is what this is for. For a failure, keep the server's log.
Begin with the output of `./panama version`. If it ends in `+dirty`, commit first: otherwise nobody can
tell later what was tested.

**Stop everything** if a file is lost, damaged or half delivered without anybody being told; if
somebody gets a file that they should not; or if a secret appears in a log.

## Stage 1: on paper

These three get built into other people's scripts. After the first real client, changing them
means running two versions side by side.

| | Now | Is it right that... |
|---|---|---|
| **1.1 URLs** | [Section 6.0](SPEC.md#60-url-layout) | paths read well in a script, and in a log? `~` means yourself, and `-` means the server or group? every address begins with `/v1/`? |
| **1.2 Names** | [Section 2.2](SPEC.md#22-names) | names of groups, channels and accounts are permanent? `Logs` and `logs` are two different channels? filenames can only have `A-Z a-z 0-9 . _ ~ -` in them, so that `Müller 報告書.pdf` arrives as `M_ller.pdf`? |
| **1.3 Fingerprints** | [Section 4.5](SPEC.md#45-fingerprints) | `sha256-{hash}-{length}` is what a client has to work out before it can send anything? |

Then read the [tentative decisions](SPEC.md#12-tentative-decisions). They were made without you, or
with you but not firmly.

## Stage 2: the mechanisms

### Setting up

On the server, from the top of the repository. The disk is small on purpose, so that it can be
filled.

```sh
go build -o panama ./cmd/panama && ./panama version
truncate -s 1G /tmp/panama.img && mkfs.ext4 -q /tmp/panama.img
sudo mkdir -p /srv/accept && sudo mount -o loop /tmp/panama.img /srv/accept && sudo chown "$(id -u)" /srv/accept
./panama init --data /srv/accept/data --admin test/admin --output admin.curlrc
```

Replace `/srv/accept/data/panama.yaml` with this. **It is for a network where nobody is listening,**
because it sends secrets in the clear. If clients are on other machines, list their network.

```yaml
transfer: {listen: "0.0.0.0:8480"}
management: {listen: "0.0.0.0:8481", plain_http: true}
metrics: {listen: "127.0.0.1:8482"}
trusted_networks: []    # such as [10.1.0.0/16]
```

Run the server in a window of its own, so that you can watch and kill it:

    ./panama serve --data /srv/accept/data

In another window, or on another machine that has a copy of the repository, the `panama` program and
`admin.curlrc`:

```sh
SERVER=127.0.0.1    # or the server's address
export PANAMA_URL=http://$SERVER:8480 M=http://$SERVER:8481
as() { PANAMA_CURL=$1.curlrc; export PANAMA_CURL; }
api() { p=$1; shift; curl -sS -K "$PANAMA_CURL" "$@" "$M/v1/$p"; echo; }
as admin
./panama apply --server $M examples/acceptance.yaml
for a in sender reader other; do ./panama secret --server $M test/$a --output $a.curlrc; done
```

### 2.1 Sending and collecting

```sh
echo "first file" >one.txt
as sender; client/panama.sh stage one.txt | tee one.fp
as reader; client/panama.sh list test/logs/billing
as sender; client/panama.sh publish "$(cat one.fp)" test/logs
as reader; client/panama.sh list test/logs/billing | tee one.id
ID=$(cut -f1 one.id)
client/panama.sh fetch test/logs/billing "$ID" got.txt && cmp one.txt got.txt && echo same
client/panama.sh ack test/logs/billing "$ID" "sha256-$(printf %064d 0)-11" || echo refused
client/panama.sh ack test/logs/billing "$ID" "$(cat one.fp)"
client/panama.sh list test/logs/billing
```

- The first `list` shows nothing: a staged file is private.
- The wrong fingerprint is refused, and the file stays owed. After the right one, the list is empty.
- `test/logs/archive` is still owed the same file (`as other`).

### 2.2 A broken upload

```sh
head -c 200000000 /dev/urandom >big
FP="sha256-$(sha256sum <big | cut -d' ' -f1)-200000000"
as sender
timeout 3 curl -sS -K sender.curlrc --limit-rate 30M -T big "$PANAMA_URL/v1/~/staging/$FP" || echo broken off
curl -sS -K sender.curlrc "$PANAMA_URL/v1/~/staging/$FP"
time client/panama.sh send big test/logs
```

- Something less than 200,000,000 is held, and the second attempt sends only the rest.
- `as reader`, the list never showed part of a file.
- **Now do it properly:** pull out the network cable instead of using `timeout`, and separately, kill
  the server with `kill -9`. Start it again, and repeat the last command. Use a new file each time.

### 2.3 What is there already is not sent again

```sh
as sender
cp big same-content
curl -sS -K sender.curlrc -T same-content -w 'sent %{size_upload} bytes\n' "$PANAMA_URL/v1/~/staging/$FP"
curl -sS -K reader.curlrc -T same-content -w 'sent %{size_upload} bytes\n' "$PANAMA_URL/v1/~/staging/$FP"
```

The first is `already held`, with 0 bytes sent. The second is refused: whoever only collects cannot use
this to find out what is there.

### 2.4 All or nothing

```sh
as sender
echo "for two channels" >two.txt; TWO=$(client/panama.sh stage two.txt)
client/panama.sh publish "$TWO" test/logs test/reports || echo refused
as reader; client/panama.sh list test/logs/billing | grep two.txt || echo "not in logs either"
```

### 2.5 A queue, and a worker that dies

```sh
as sender; for i in 1 2 3; do echo "job $i" >job$i; client/panama.sh send job$i test/jobs; done
as reader; client/panama.sh claim test/jobs/workers 0 alive | tee mine
as other; client/panama.sh claim test/jobs/workers 0 doomed | tee lost
as reader; client/panama.sh get "$(cut -f1 mine)" work.txt; client/panama.sh done "$(cut -f1 mine)"
client/panama.sh working test/jobs/workers
client/panama.sh requeue test/jobs/workers "$(cut -f3 lost)"
client/panama.sh claim test/jobs/workers 0 alive
as other; client/panama.sh done "$(cut -f1 lost)" || echo "it was taken away"
```

- No two workers ever have the same job.
- `working` shows what the dead worker left. The next claim gets that job, because it is the oldest.
- **Is it right that Panama never gives a job back by itself?** It was left to other systems on purpose.

### 2.6 Joining late, and only looking

```sh
as admin
for b in true false; do
  printf 'groups: {test: {channels: {logs: {subscriptions: {backlog-%s: {purpose: Came later, team: Testing, backlog: %s, accounts: [test/other]}}}}}}\n' $b $b >join.yaml
  ./panama apply --server $M join.yaml | head -1
done
as other
client/panama.sh list test/logs/backlog-true
client/panama.sh list test/logs/backlog-false
for b in true false; do api test/logs/subscriptions/backlog-$b/end --json '{"reason": "Only a test"}' >ended; done

as admin
printf 'groups: {test: {channels: {logs: {subscriptions: {look: {purpose: Curious, team: Testing, backlog: true, courtesy: true, accounts: [test/other]}}}}}}\n' >join.yaml
./panama apply --server $M join.yaml | head -1
as other
client/panama.sh list test/logs/look | tee look.id
ID=$(head -1 look.id | cut -f1)
client/panama.sh fetch test/logs/look "$ID" looked.txt
client/panama.sh ack test/logs/look "$ID" "$(cat one.fp)" || echo "nothing to acknowledge"
client/panama.sh list test/logs/look "$ID"
```

- One has every file that was there, even though others have collected it. The other has none.
- `look` is a courtesy. It sees everything, before and after fetching it. The last list has only what came
  after the first file, because the client said so, and not because Panama remembers.
- In 2.7 and 2.8, nobody is asked about `look`, but it is on record as somebody who looks.
- **Is "courtesy" a word that your users would understand?**

### 2.7 Silence is noticed

By now `test/logs/archive` has collected nothing for more than two minutes, and
`test/logs/nightly` has sent nothing for more than three. If not, wait.

```sh
as admin
api -/attention
curl -sS "http://127.0.0.1:8482/metrics" | grep -E '^panama_(subscription_late|publisher_overdue)' || echo "run this on the server"
api test/logs/subscriptions/archive/follow-up
```

- Would the draft message make sense to whoever got it, a year from now?
- In the browser (2.11), do the same from the first page. Try each answer: it is broken, it is not
  needed, that is the wrong person.
- Collect the files. The alert goes away by itself.

### 2.8 Before turning something off

```sh
as admin
api test/logs/impact
printf 'groups: {test: {channels: {logs: {stage: deprecated, notice: "Use test/new-logs from March"}}}}\n' >stage.yaml
./panama apply --server $M stage.yaml
as reader; client/panama.sh list test/logs/billing
as admin; sed -i 's/deprecated/closed/' stage.yaml; ./panama apply --server $M stage.yaml
as sender; client/panama.sh send one.txt test/logs || echo refused
as admin; printf 'groups: {test: {channels: {logs: {stage: active, notice: ""}}}}\n' >stage.yaml; ./panama apply --server $M stage.yaml
```

- `impact` says who would miss it, whom to ask, and when each last collected something.
- Everybody who still uses the channel is told, without asking.
- **This is what the project is for.** Would it have helped at Optus?

### 2.9 Keeping, deleting and shredding

First, a file that is promised for a day, and must be gone after it.

```sh
as sender; echo "shred me" >secret.txt; client/panama.sh send secret.txt test/private
as admin; api "test/private/messages"
```

- After 24 hours, look again. `content_available` is `false`, and the subscription `slow` has *missed* it,
  on the record. Nothing under `/srv/accept/data/files` is that file any more.

Now fill the disk. `test/scratch` promises nothing, and `test/kept` promises a day.

```sh
send() { head -c 100000000 /dev/urandom >fill; as sender; client/panama.sh send fill "$1" >/dev/null && echo sent || echo refused; }
for i in 1 2 3 4 5 6 7 8 9 10 11 12; do send test/scratch; done
as admin; api "test/scratch/messages" | grep -o '"content_available":[a-z]*' | sort | uniq -c
for i in 1 2 3 4 5 6 7 8 9 10 11 12; do send test/kept; done
as admin; api "test/kept/messages" | grep -o '"content_available":[a-z]*' | sort | uniq -c
printf 'groups: {test: {channels: {kept: {retention: {min_days: 0}}}}}\n' >kept.yaml
./panama apply --server $M kept.yaml | head -1
send test/kept
```

- Files in `scratch` make room for newer ones, the oldest first, and never fail.
- Then `kept` takes over their space. When only guaranteed files are left, uploads are **refused**,
  and nothing that was promised is deleted.
- Once `kept` no longer promises anything, there is room again.
- **Is refusing right?** The other choice is to break the promise.

### 2.10 Who is who

```sh
as admin
api test/-/accounts/other -X PATCH -H 'If-Match: "1"' --json '{"believed_from": ["127.0.0.1"]}'
curl -sS -H 'Panama-Account: test/other' "$PANAMA_URL/v1/~"; echo
curl -sS -H 'Panama-Account: test/sender' "$PANAMA_URL/v1/~"
curl -sS "$PANAMA_URL/v1/-/util/source"
api test/-/accounts/reader/roles
api test/-/accounts/reader -X PATCH -H 'If-Match: "1"' --json '{"disabled": true}'
as reader; client/panama.sh list test/logs/billing || echo "locked out at once"
as admin; api test/-/accounts/reader -X PATCH -H 'If-Match: "2"' --json '{"disabled": false}'
api "-/audit?limit=5"
```

- `--json` needs `curl` 7.82. Before that, it is `-H 'Content-Type: application/json' -d`.
- Use the real address of a client, and try from another. Try a client that has IPv6.
- If you use a proxy, do the check in [proxies.md](guide/proxies.md), and list `ADDRESS via PROXY`.
- `disabled` and `believed_from` are in the audit log, with what was there before.

### 2.11 In a browser

```sh
./panama password --server $M test/admin
./panama password --server $M test/pat
```

Open port 8481 of the server. As `test/admin`:

1. Follow up a silent subscription from the first page.
2. Make a group, an account, a channel, a publisher and a subscription, using nothing else.
3. Change the same channel in two tabs. The second one to save must be told.

As `test/pat`, who is an ordinary person:

4. Publish a large file to `test/reports`. Look at other pages, and unplug the network for a while.
5. Collect it from `test/reports/pat`: download it, and give it back to say that you have it. **Is that
   extra step worth it?** Try giving back the wrong file.
6. Open that subscription, and "Commands for a script". Paste them into a terminal that has a secret of
   `test/pat`. Do they work as they are, from another machine too? If the address in them is wrong, set
   `transfer: address:`.

Then, signed out, open **Help.** Pick something that you did above, and see whether you could have done it from
the page alone. **Is it a problem that strangers can read this?**

### 2.12 Copies, moving, and a clock that jumps

Follow [moving.md](guide/moving.md) as somebody would who had never seen it, and move `test/logs` to a
second server while a script keeps sending to it. Nothing may be lost; something may arrive twice.

Then, on a machine whose clock you can spoil: stop the server, set the clock 40 days ahead, and start
it. Nothing may be deleted. The first page in the browser says what happened, and an administrator can
accept it. Put the clock right instead, and the alarm goes away.

### 2.13 Metrics

Follow [metrics.md](guide/metrics.md) with your own VictoriaMetrics. Stop the server, and separately the
whole machine: both must raise an alarm. Look at the metrics as you would for a real service. **What
would you put on a dashboard?** There is none yet, and your answer decides what it shows.

### Clearing up

```sh
sudo umount /srv/accept && rm /tmp/panama.img || echo "stop the server first"
```

## Stage 3: your environment

These are the gaps in what has been tested so far. The first four matter most.

| | Try | Because |
|---|---|---|
| **3.1** | 2.1 and 2.2 from the **oldest systems** that you have, with their own `curl` and shell | Old clients are why ITFTU was painful. Only `curl` 8.5 has been used. HTTPS from them is a separate question |
| **3.2** | Cut the **power** during an upload, and just after a publish succeeds | Every run of the tests kills the program 25 times while it works. That says nothing about disks that lie about having written |
| **3.3** | Everything in 2.10 with **IPv6** | It has only been simulated |
| **3.4** | `python3 test/webdriver.py firefox`, then use the UI in **Firefox** | Only Chrome and WebKit have been used. `pip install selenium` first |
| **3.5** | A file as large as your largest, **100 GB** or so | The largest so far was 5 GB |
| **3.6** | Your busiest hour: that many clients and files at once | There has been no test of sustained load. The design assumes at most 1 TB a day |
| **3.7** | HTTPS and client certificates from **your own CA** | Only home-made ones have been used |
| **3.8** | Safari on a Mac, and the server on macOS or FreeBSD, if you care about any of them | It builds for both, and has run on neither |

## Stage 4: people

Give somebody who has never seen Panama the browser, an account, and these. Do not help. Write
down where they stop, and what they expected instead.

1. "The billing people say that their files have stopped. Find out what is going on."
2. "We want to switch off `test/logs`. Can we?"
3. "A new site needs to send us its logs every night. Set it up, and tell them what to do."

Then give somebody else a terminal with `curl`, and the third one's answer.

**They can use the help, and nobody to ask.** Write down each time that they look for something there: did they
find it, and what did they call it?

## Stage 5: a pilot

Pick one real flow that somebody would miss, but not at once. Run it through Panama **beside** whatever
carries it now, for a month, and compare what arrives.

- Let its people forget about it. Then break one end on purpose, without telling anybody, and see how
  long it is until somebody does something.
- Restore the server from a dump on another machine, once, and find out how long that takes.
- At the end, ask: did the record of who and why turn out to be true? Did an alarm go off for
  nothing, or fail to? What did people do outside Panama, because it was easier?

## What counts as accepted

1. Stage 1 is settled, in writing.
2. Everything in stage 2 passes, or is changed until it does.
3. 3.1 to 3.4 pass, or what does not work is written down as not supported.
4. The pilot lost nothing, and its deliberate break was noticed.

After that, the formats in stage 1 are fixed, databases are always brought up to date, and the
version number begins with 1.
