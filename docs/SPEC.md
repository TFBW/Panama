# Panama version 1 specification

**Status:** draft 35, 2026-12-26. **Adopted tentatively** as the basis for building. Supersedes earlier drafts and all 2024 documents. Structure is covered in `docs/ARCHITECTURE.md`, and the form of the API in `api/openapi.yaml`.

**Reading the markers:** **[Agreed]** marks what the senior engineer decided directly. Everything else, including every number, is **tentative**: adopted for now, and expected to change if operational experience shows it does not work. Section 12 lists what would be expensive to change later.

**Not everything here is built.** Whatever is marked *stage 5* or *stage 6* is only designed (11.1).

## 1. Purpose

Panama moves bulk files between systems and keeps a record of every flow: who publishes, who collects, why, and whether it is still happening. **[Agreed]**

Typical payloads are large log files and database reports. Files can be transferred with `curl`. **[Agreed]**

The people involved are not adversarial, but **they forget about their infrastructure. [Agreed]** When a recipient stops collecting, Panama must supply everything needed to ask the right person the right question:

> We've noticed that you stopped collecting the daily frobnicator log files. Is your automation broken, or do you not need them any more?

### 1.1 Scenarios

All four are design targets. **[Agreed]**

| | Scenario | Character |
|---|---|---|
| A | **Public-facing** | External parties collect data. Some of them have accounts; some data is for anybody at all, and is served by something else (9.7) |
| B | **Internal** | Transfer between units of one organisation. Not reachable from outside. A channel is a record of an arrangement between units |
| C | **System integration** | Part of a private, possibly air-gapped network, such as a render farm. Security is mostly physical. Managed by API |
| D | **Remote collection** | Many unattended sites send files to a central server over unreliable links |

They share one core. Differences are independent settings, not separate modes:

| Setting | A: Public | B: Internal | C: Integration | D: Remote |
|---|---|---|---|---|
| Automation identity (7.1) | Basic or certificate | Basic or certificate | Stated or Basic | Certificate or Basic |
| Groups (9.2) | Private, or for outsiders | Visible | Visible | Visible |
| Upload shortcut (4.5) | Group or off | Group | Server | Group |
| Managed through | UI and API | Mostly UI | API and file | API and file |
| HTTPS | Expected | Optional | Not used | Expected, if sites cross an untrusted network |
| Reviews (3.4) | On | On | Off | On |

An organisation needing both A and B can run two servers, with the public one supplied by the internal one through the agent (9.8). The internal server then never faces the Internet.

### 1.2 Out of scope for version 1

- Multiple server nodes and high availability
- Delivery to subscribers by the server itself. The agent does that, as a client (9.8)
- Content inspection, transformation and plugins
- Sending email or chat messages. Alerts go through the metrics system, and a script that the agent runs can send anything
- Public sign-up. An organisation can build its own on the API (9.2) **[Agreed]**
- Databases other than SQLite, and object storage such as S3

## 2. Concepts

| Term | Meaning |
|---|---|
| **Group** | A tenant or organisational unit. Owns channels and accounts |
| **Channel** | A named stream of files, belonging to one group |
| **Publisher** | A standing arrangement to send files to one channel |
| **Subscription** | A standing arrangement to collect everything sent to one channel |
| **Fingerprint** | A file's identity: hash algorithm, hash and length (4.5) |
| **Message** | One published file: fingerprint, name, description, publisher and time |
| **Delivery** | One message owed to one subscription |
| **Account** | A person or a system known to Panama. Both can be given any role |
| **Client** | Whatever program is making a request on behalf of an account |
| **Staging area** | An account's private holding place for uploads |

### 2.1 Patterns

1. Every subscription is owed every message published while it is active. It can also begin with a **backlog:** every message whose file the channel still has (5.1).
2. If a subscription is a queue, its subscribers compete, and each message goes to only one of them.
3. A **courtesy subscription** is owed nothing. It only shows what the channel has (5.1).
4. A channel can also be **readable** without a subscription, by accounts of chosen groups. Nothing is owed to them, but who reads it is on record (5.3).
5. A **public** channel is also put in a directory, for a web server to give to anybody (9.7).

**One subscription is one claim to every file.** For each of several readers to have every file, give each a subscription. Accounts that share a subscription share one view: as soon as one of them has acknowledged a file, it is gone for the others. That suits a person and a script that do the same job, and nobody else, so the browser and `panama apply` both point it out.

| Pattern **[Agreed]** | Arrangement |
|---|---|
| One-to-one | One publisher, one subscription |
| One-to-many | One publisher, several subscriptions |
| One-to-all | A readable channel, for everybody with an account, or a public one, for everybody |
| Many-to-one | Several publishers, one subscription |
| Work queue **[Agreed]** | One subscription, made a queue, with several subscribers |

### 2.2 Names

Groups are the top level, and channel names are unique within a group. **[Agreed]** Accounts belong to a group in the same way.

| Thing | Full name | Example |
|---|---|---|
| Group | `{group}` | `isp-ops` |
| Channel | `{group}/{channel}` | `isp-ops/frobnicator-logs` |
| Subscription | `{group}/{channel}/{subscription}` | `isp-ops/frobnicator-logs/archive` |
| Account | `{group}/{account}` | `billing/report-loader` |

An account can be given a role in another group's channel. In scenario B that is the normal case: one unit's account collects from another unit's channel.

Each part, and each filename, uses only `A-Z a-z 0-9 . _ ~ -`, starts with a letter, digit or `_`, and is at most 200 characters. Names never need URL encoding, and are safe for a shell script to use as a local filename.

Group, channel and account names are permanent, because they are built into scripts. Each also has a **title**, which can be changed freely.

A name in a channel refers to a file without being its identity, much as a symbolic link does. **[Agreed]** The same content may appear in several channels, or several times in one, under different names.

### 2.3 Naming policy

Each channel can have its own naming policy. **[Agreed]**

| Setting | Meaning | Default |
|---|---|---|
| `pattern` | A regular expression that the **whole** of a supplied name must match | Any valid name |
| `template` | Builds the final name from `{name}`, `{publisher}`, `{date}` (`2027-01-31`), `{time}` (`235959`) and `{seq}` | Name as supplied |
| `duplicates` | `allow`, or `refuse` a final name that the channel has already | `allow` |
| `time_zone` | For dates and times, such as `Australia/Sydney` | `UTC` |

- `{seq}` is the number of the message in the channel. It rises by one with each, has no gaps, and carries on if the channel moves to another server.
- With `refuse`, a name is taken for as long as the message is on record, **whether or not its file is still kept.** Otherwise the answer would depend on how full the disk is. Withdrawing a message frees its name, so that a corrected file can take its place.
- **A name that breaks the policy is refused with `422`,** and nothing is published to any of the named channels. The file stays in staging, and can be published under another name without sending it again.
- The publish response gives the final name in each channel, since templates may make them differ. A repeated request is recognised by the name that was supplied.
- `preview` (6.6) answers in advance.

A channel can also have a limit on the size of a file (`max_file_bytes`), below the server's own. A larger one is refused with `413` when it is published.

## 3. The record

The contract between parties is a matter of record. There is no approval or acceptance step for its terms. **[Agreed]**

### 3.1 What is recorded

| Field | Channel | Publisher | Subscription |
|---|---|---|---|
| Purpose: what it is and why it exists | Yes | Yes | Yes |
| Responsible team, and a contact | Yes | Yes | Yes |
| Created: when and by whom (automatic) | Yes | Yes | Yes |
| Notes (3.2) | Yes | Yes | Yes |
| Description of the content and its format | Yes | | |
| Retention: a minimum and a maximum | Yes | | |
| Longest expected gap between files | | Yes | |
| What depends on the files | | | Yes |

Purpose and responsible team are required. Purpose must be plain language that means something to a stranger years later.

A team outlasts a person, so **the team is the primary contact** and the named person is a convenience.

### 3.2 Notes

Each record carries a commentary: dated notes, each with its author. **[Agreed in principle]** Notes are added, never edited or deleted, so the history can be trusted. Panama adds its own entries for changes to settings, contacts and state, saying who made the change and what was there before.

Anyone who can see a record can add a note to it, whether or not they manage it: the person who knows why a subscriber went quiet is often neither.

### 3.3 Following up a silent subscriber

A late subscription's page shows, together:

- the channel's purpose, and what this subscription is for
- the team and contact
- when collection stopped, and how often it used to happen, if at least four visits show a habit
- how many files are waiting, and until when they are safe
- all notes

It also offers a **draft message** built from that information, ready to copy.

The outcome is recorded in one step:

| Answer | Action |
|---|---|
| **It's broken** | Silence the alert until a chosen date, saying why, which becomes a note |
| **Not needed any more** | End the subscription, with the reason kept |
| **Wrong contact** | Correct it; the old one stays in the notes |

If the last subscription ends, other than courtesies (5.1), the channel is flagged as having no readers. Its publisher's team is the next conversation, since they may be producing files for nobody.

### 3.4 Reviews

A subscription has a review date, by default 12 months after it was created. When it passes, the subscription is flagged until one of its subscribers, or whoever manages it, confirms that it is still needed, which sets the next date and leaves a note. **Nothing is ever cancelled automatically.** Reviews catch what Panama cannot detect: a job that collects files nobody reads. They can be turned off for one subscription, or by default for the whole server.

## 4. Message lifecycle

### 4.1 Staging, then publishing

Every upload goes first to the account's private staging area. Publishing is a separate step. Files are immutable once committed. **[Agreed]**

**Staging**

An upload is addressed by its fingerprint, so its length and hash are declared before any content is sent. **[Agreed]**

1. The server checks identity, algorithm, declared length and free space, and refuses at once if any is unacceptable.
2. If the account already holds that content, the server says so and no content is sent (4.5).
3. Otherwise it writes to a partial file, computing the hash.
4. When all content has arrived, its length and hash must match its name. If not, it is discarded and refused with `422`.
5. The file is flushed to disk and committed to the content store. Only then does the client receive `201`.

From this point the content can never change. Only its owner can see it, and it can be published or discarded. The uploader may supply a filename, so that a person looking at the staging area sees more than hashes.

**Publishing**

1. The server checks that the account may publish to **every** channel named.
2. One database transaction creates a message in each channel, and one delivery per active subscription.
3. Only then does the client receive `201`.

Publishing moves no data, so it is quick however large the file. It is all or nothing: a file never appears in some of the named channels but not others.

A staged file is published once. Repeating the same request returns the original result, so **a client that loses the response can safely ask again**. Changing the channels or name gets `409`.

To publish the same content again deliberately, stage it again first. This transfers nothing, since the account already holds it. Two identical reports on successive nights are therefore two messages, as they should be.

One limit follows: if two programs using the same account publish identical content under the same name to the same channels at the same moment, they may be treated as one.

**Limits**

- Only accounts that are a publisher on at least one channel may use staging.
- Uploads are refused if they would leave less than 10% of the disk free.
- Unpublished uploads are discarded after 7 days.
- Each account can have a staging quota: its own, or the server's default, which is no limit unless configured. It counts the full size of every file, even when storage is shared with another copy; otherwise the numbers would reveal what others hold.
- A complete but unpublished upload suggests a script that fails halfway. It is shown on the account's page and counted in the metrics.

### 4.2 Interrupted uploads

Scenario D makes these essential. **[Agreed: remote collection is included]**

- A partial upload is kept for 7 days, identified by account and fingerprint.
- The client asks how much has arrived, then continues with a `PUT` carrying `Content-Range`. `curl -C {offset} -T {file}` does this without help.
- The hash check covers the whole file, so a damaged partial can never be committed.
- A new attempt takes over from an older one for the same content.
- A client can ask before it sends anything, with an empty `PUT` that has `Content-Range: bytes */{length}`. It gets either the refusal that the upload would get, or how much is held. `curl` does not need this, because it waits for permission. Browsers do: tested, WebKit reports only a lost connection if it is refused while it is still sending, and so would try again for ever.

This is simpler for `curl` than the draft IETF resumable upload standard, which could be added later beside it.

### 4.3 Delivery states

| State | Meaning |
|---|---|
| **Pending** | Owed to the subscription and not yet acknowledged |
| **Claimed** | In a queue: in somebody's work area, not finished (6.2). Still counts as owed |
| **Acknowledged** | The client confirmed receipt with the correct hash |
| **Missed** | The content was deleted before acknowledgement |
| **Cancelled** | The subscription ended, or the message was withdrawn, first |

Only pending and claimed deliveries change state, except that finished work can be queued again. First and latest fetch times are recorded alongside, so "fetched but never acknowledged" is distinguishable from "never fetched".

Delivery is **at least once**. A client that fails between saving a file and acknowledging it will be offered it again.

### 4.4 Withdrawing a message

Immutable files cannot be corrected, so a file published by mistake is **withdrawn**. Whoever has not collected it is no longer owed it, the content is no longer served, and it is deleted at once unless something else needs it. The record remains, including who had already collected it. A correction is a new message.

- Any account of the message's publisher can withdraw it, while that publisher lasts. So can whoever manages the channel. They must say why, and that becomes a note on the channel.
- Each channel is separate. A file published to two has to be withdrawn from both.
- Repeating the original request to publish gets `409`, not the success that it got before. Staging the file again makes a new start.

### 4.5 Fingerprints

Every file is identified by a fingerprint, used for addressing, deduplication and integrity checking. **[Agreed]**

```
sha256-{hash in lower-case hex}-{length in bytes}
```

- **The algorithm is part of the name,** so it can change. **[Agreed]** Version 1 accepts only `sha256`. An unknown algorithm gets `400`, with a list of those accepted.
- When a second algorithm is added, the server computes both on arrival, so that one file is not stored twice under two names.
- Broken algorithms such as MD5 and SHA-1 must never be accepted, even for old clients. With those, two different files can be made to share a fingerprint.
- Hex is used because it is what `sha256sum` and `openssl` print. The form is also a valid filename on every common system.

**The upload shortcut.** The server can decline an upload when it already has the file. **[Agreed]** To the uploader this is success: `200`, with no content sent. How widely it looks is a server setting:

| `upload_shortcut` | Declines a file already held |
|---|---|
| `group` (default) | in the account's own group, or uploaded earlier by the account |
| `server` | anywhere on the server |
| `off` | never |

**[Agreed: per group or system-wide, and possibly off, but not off by default]**

Storage is always deduplicated across the whole server, whatever this setting. **Each tenant sees the system as theirs alone. [Agreed]** Under `group`, a file held only by another tenant is uploaded in full, with nothing to suggest it was already there.

Only a publisher can ask, and knowing a fingerprint does not permit download. **[Agreed]** What remains is that an account able to both publish to and collect from a channel could obtain a file by quoting its fingerprint. The `group` setting confines that to files within its own group. A message whose content was declared but not uploaded by that account is marked so in the audit log.

With any setting, repeating a completed but unpublished upload is recognised as a retry, and partial uploads can be resumed. **Starting again from an earlier point keeps what had arrived beyond it,** until it is written over. Chrome needs that: when a connection breaks, it can send the whole request again by itself, and it was seen to throw away 20 MB like that.

**Integrity.** Content is checked on arrival, by the subscriber's acknowledgement, and by a background scan that rereads stored files. Deduplication makes this matter more: one damaged copy affects every message that uses it. A damaged file is not served (`503`) or counted as held, so uploading it again repairs it, whoever does so. It is still owed to whoever was waiting for it. A file that is missing altogether, such as after restoring a server (9.5), is treated the same.

The scan reads each file every 30 days by default, at no more than 50 MB/s, starting with whichever has waited longest. At that speed it can keep up with about 130 TB. It does not look at each file as it is served: the subscriber's own check does that.

### 4.6 Retention

A channel has two limits. **[Agreed]**

| Limit | Meaning |
|---|---|
| `min_days` (default 14) | A **guarantee.** Until then, a file is not deleted, even if everybody has collected it. 0 means that there is none |
| `max_days` (default none) | A **duty.** By then, the file is deleted, whoever still wants it |

**Between the two, a file can be reclaimed.** It stays, and can still be collected, for as long as there is room. It goes only when its space is needed.

- **Space is reclaimed when an upload would leave less free than the floor** (default 10% of the disk). **[Agreed]** Files past their guarantee go in the order in which they are **due:**

  | The file | Is due |
  |---|---|
  | Nobody is waiting for it | as soon as its guarantee is over, so the furthest past it goes first |
  | Somebody is waiting, and the channel has a `max_days` | at that deadline, so the nearest to it goes first |
  | Somebody is waiting, and there is no `max_days` | after all others |

  A file that something other than Panama holds a link to is passed over, because deleting it would free nothing (9.7). *Stage 5.*

- So **nothing that somebody waits for is reclaimed while something else will do.** A channel that should keep its files for longer once they are collected needs a longer `min_days`; a `max_days` only ever makes files go sooner.
- **If that would not free enough, nothing is deleted,** and the upload is refused with `507`. No file is lost for nothing.
- **So the disk must have room for everything that is guaranteed.** With the default, that is 14 days of all that is published. A channel whose files are of no use once collected can have `min_days: 0`, with `max_days` as the longest that a file may wait.
- **A disk filled up to the floor is normal,** and no cause for alarm. The metrics say how much of it could be reclaimed. It also means that Panama should have a disk or partition of its own.
- In a queue, the guarantee starts again when somebody claims a file, and when it is queued again. **The deadline never does.** At the deadline a claim is ended.
- Finished work can be queued again for as long as its content lasts.
- A file still waiting when it is deleted counts as **missed.**
- The same content may be in several channels, but is stored once. It is reclaimed only when all of them allow it, and is due when the last of them is. **A deadline applies to a channel, not to the content:** the file is gone from that channel, but if another has the same file, its content remains on the disk. So does a copy in somebody's staging area.
- **Deleted means deleted, not overwritten.** On solid-state disks and copying filesystems, overwriting a file does not reliably destroy it. Where that matters, encrypt the disk, or the files (section 8).
- Deadlines are met to within a second or so while the server runs. If it was stopped, they are dealt with when it starts, unless that was for so long that the clock is in doubt (4.7).
- Lowering `min_days` deletes nothing by itself. Lowering `max_days` can delete files at once, or within the hour.
- Message and delivery records outlive the content, by default until 400 days after publication (`record_days`). **What was missed, and by whom, stays on record.**

### 4.7 When the clock cannot be trusted

A clock that leaps ahead makes files seem to have reached their deadline. A server that was off for a month sees exactly the same, and then it is true. Panama cannot tell the two apart, so it raises an alert and asks. **[Agreed in principle]**

It keeps a **trusted time**, which moves on with the clock for as long as the clock moves in reasonable steps, and otherwise with the time that Panama has measured itself running. If the two are a day or more apart (`clock_jump_hours`), then until that is settled:

- there is an event, `panama_clock_jump_seconds` is not zero, and `/v1/-/clock` explains
- **everything is deleted by whichever time is earlier:** deadlines, reclaiming, staging and old records
- everything else goes by the clock, including who is late

It is settled when an administrator accepts the clock, after which whatever is overdue is deleted at once; when the clock comes right by itself; or when Panama has run for 72 hours with nobody saying anything (`clock_wait_hours`). It cannot wait for ever, because deleting files on time can be a duty.

What was published while a clock was wrong keeps the wrong time.

## 5. Noticing silence

### 5.1 Subscriptions

| Health | Condition |
|---|---|
| **Current** | Nothing has waited for longer than the alert threshold |
| **Late** | Something has waited for longer than that |
| **Missing data** | A delivery has been missed since the last acknowledgement |

The threshold defaults to half the channel's `min_days`, leaving time for the conversation before data can be lost. Without a guarantee, it is half of `max_days`, or 7 days if there is none.

**With or without a backlog.** Whoever creates a subscription chooses, with `backlog`, whether it begins with the files that the channel still has. **[Agreed]** Without, which is the default, it is owed only what is published from then on.

- It is chosen once, stays on record, and cannot be changed. The event says how many files there were.
- It works for a queue as well, such as to do all the work again. The oldest goes first.
- **A file counts as waiting only from when the subscription was created,** so that nobody is late on the first day.
- **A file gets no more time because of it.** Its guarantee still runs from when it was published. Otherwise anybody could fill the disk of a server by joining its open channels. So a file that is past its guarantee can go before it is collected, and then counts as missed.
- **They are still files that somebody is owed.** Whoever only wants to look at them needs a courtesy subscription instead.

**Courtesy subscriptions.** With `courtesy`, a subscription only shows what the channel has: with `backlog`, everything, and without, everything published since it was created. **[Agreed]**

- **Panama keeps no track of which files it has had,** so there is nothing to acknowledge, and trying to is refused. Listing it always shows everything. A client that wants only what is new gives the last ID it saw, as `after`.
- **No file is kept for it,** at all. It makes no difference to when a file is deleted, or in which order.
- **It is never late, and never misses anything,** so nobody is asked about it. It gets a review date only if somebody sets one.
- **It does not count as a reader.** A channel that has nothing else is flagged as having no readers, because its files are still produced for nobody who needs them.
- It is on record like any other, with when it last asked for files, and last fetched one. Before a channel is closed, it is listed after those who would miss it.
- It cannot be a queue, and **nothing can be said to depend on it.** If something does, it needs an ordinary subscription.
- Like a backlog, it is chosen once. Whoever starts to rely on the files needs a new subscription.

Health is worked out whenever somebody asks, so it is never out of date. Only an acknowledgement ends "missing data"; fetching proves nothing. A subscription that is both late and missing data shows the second, and the metrics show both. Silencing holds back alerts, and changes neither the health nor what will be deleted.

The time of the last request is also shown, even if there was nothing to collect. It separates a client that has vanished from one that still asks but no longer completes. It is written to disk every 30 seconds, so a crash can lose the latest.

### 5.2 Publishers

Each publisher may declare the longest expected gap between files. If that passes, it is **overdue**. One that has never published counts from when it was created.

This belongs to the publisher, not the channel. With 200 sites feeding one channel, the channel always looks busy, and one dead site would go unnoticed.

### 5.3 Visitors

*Stage 5.* A **visitor** is an account that reads a readable channel without a subscription (6.3). It has not said why it does, and nobody asks it to, because this is courtesy data with no workflow. **[Agreed]**

**It is still on record,** since we know who it is: for each visitor and channel, when it first and last fetched a file, and how many it has fetched. **[Tentative]** Panama exists to say who would miss something, and this costs nobody anything.

- Whoever sees the whole channel sees its visitors, with the team and contact of each account. They come last in a channel's impact, after those who would miss it and those who only look.
- A visitor is never late, and no file is kept for it. If a script relies on the files, it needs a subscription.
- A channel with no subscriptions is not flagged as having no readers if a visitor has fetched something in the last 30 days.
- A visitor is forgotten once it has fetched nothing for as long as records are kept (`record_days`).
- Somebody who has a subscription, and collects through that, is not a visitor.

For a public channel, Panama does not know who reads it. Section 9.7 has what little it can tell.

### 5.4 Turning off a channel

A channel's page shows its impact: every publisher and subscription that has not ended, with its record, health and last activity. After those come its visitors, and whether it is public. **[Agreed in principle]**

| Stage | Publishing | Collecting |
|---|---|---|
| **Active** | Yes | Yes |
| **Deprecated** | Yes | Yes, with a notice in the UI and in a `Panama-Notice` response header |
| **Closed** | Refused with `410` | Pending deliveries only |
| **Archived** | Refused with `410` | No; records remain |

- A channel can go from any stage to any other. Archiving cancels whatever was still owed, and opening the channel again does not bring that back.
- A closed or archived channel takes no new publishers or subscriptions, and nobody on it is overdue.
- The notice also appears when a closed channel is collected from, because nothing more will come, and in the error that anyone gets who is refused because of the stage. The shell client prints it to standard error, where scheduled jobs usually report trouble.

### 5.5 Ending one relation

A publisher or subscription **ends**, for a stated reason. It is never deleted. Its record and notes remain, it can no longer be changed, and its name cannot be used again.

- **Publisher:** whoever manages the channel can end it. What it published can still be collected.
- **Subscription:** whoever manages the channel can end it, and so can any of its subscribers. Whatever it was still owed is cancelled, not missed, and no longer keeps any file.
- Both disappear from the metrics.

### 5.6 History

Every message ever published to a channel is listed, with what became of it at each subscription, until its record is pruned (4.6). Anyone who can see the channel can see this, **except for fingerprints:** quoting one can be enough to publish a file that one never had (4.5). Those are only for administrators, and accounts that publish to the channel or collect from it.

## 6. Transfer interface

### 6.0 URL layout

| Path | Contains |
|---|---|
| `/v1/{group}/{channel}/...` | A channel, its messages, publishers and subscriptions |
| `/v1/~/...` | The calling account: staging area, work area, session, own subscriptions |
| `/v1/{group}/-/...` | Administration of a group: accounts, roles, metrics |
| `/v1/-/...` | Administration of the server: groups, settings, audit log |
| `/v1/-/util/...` | Utility functions, for any account (6.6) |
| `/` on the management port | The browser UI |
| `/help/{page}` | The guide, as Markdown (9.6). Anybody can read it |
| `/files/{file}` | What comes with Panama and clients may need: `panama.sh`, `openapi.yaml`, and the examples. Anybody can read them |

`~` means "me", as it does for a Unix home directory, and `-` means "this level itself". Names cannot begin with either, so nothing a tenant creates can collide with them.

### 6.1 Operations

| Operation | Request | Success |
|---|---|---|
| Upload progress | `GET /v1/~/staging/{fingerprint}` | `200`, bytes held; equal to the length if nothing need be sent |
| Ask whether a file may be sent | `PUT /v1/~/staging/{fingerprint}` with `Content-Range: bytes */{length}` and no content | `200`, bytes held, or `already held` |
| Upload to staging | `PUT /v1/~/staging/{fingerprint}?name={filename}` | `201`, or `200` if already held |
| Publish | `POST /v1/~/staging/{fingerprint}/publish?channel={group}/{channel}` | `201`, channel, message ID and final name for each |
| List staging | `GET /v1/~/staging` | `200`, own uploads |
| Discard | `DELETE /v1/~/staging/{fingerprint}` | `204` |
| List | `GET {subscription}/messages` | `200`, pending messages, oldest first, at most 1,000. `?after={id}` leaves out everything up to that message |
| Fetch | `GET {subscription}/messages/{id}/content` | `200`, or `206` for a range |
| Acknowledge | `POST {subscription}/messages/{id}/ack?fingerprint={fingerprint}` | `200` |

`{subscription}` stands for `/v1/{group}/{channel}/subscriptions/{subscription}`.

- Responses are plain text by default, for shell scripts. `Accept: application/json` selects JSON.
- List returns tab-separated ID, fingerprint, publication time (UTC), publisher and filename, at most 1,000 lines.
- `?wait={seconds}` on list holds the request, for up to 60 seconds, until something is available.
- Fetch does not remove anything. Only acknowledgement does. `HEAD` is refused, because it would record a collection that never happened.
- Acknowledging requires the fingerprint of what the client actually saved, computed from the saved file and not copied from the list. A wrong one gets `422`, is counted, and leaves the delivery pending. Repeating a correct acknowledgement succeeds.
- `name` is optional when uploading. It may also be given when publishing, to set or change it. With neither, the fingerprint is used.
- Publishing accepts an optional description as the request body: plain UTF-8 text, up to 1,000 characters. It is kept with the message.
- Uploading requires `Content-Length`, which must agree with the fingerprint.
- `curl` waits for permission before sending a large body, so a declined or refused file costs almost no traffic. The server must therefore answer before reading any content.
- `channel` may be repeated to publish to several channels at once.
- An account with more than one publisher record on a channel must name one, with `channel={group}/{channel}:{publisher}`.

With Basic authentication, sending a file takes two `curl` commands and something to compute SHA-256:

```sh
fp=sha256-$(sha256sum <frob.log | cut -d' ' -f1)-$(wc -c <frob.log)
curl --fail --netrc -T frob.log "$url/v1/~/staging/$fp?name=frob.log" &&
curl --fail --netrc -X POST "$url/v1/~/staging/$fp/publish?channel=isp-ops/frobnicator-logs"
```

A file must be complete before its upload starts; see 6.5 for streaming.

### 6.2 Work queues

A subscription can be made a **queue**. Its subscribers then compete: each message goes to one of them, and is no longer available to the rest. **[Agreed]** Other subscriptions to the same channel are unaffected, so a channel can feed a queue of workers and an archive at once.

The usual workflow is **claim, work, delete. [Agreed]** Claiming moves the message from the queue to the claimant's **work area**: a private place, like the staging area, where it can fetch the file, and delete it when done. The move is a single database transaction, so exactly one subscriber wins, however many try at once. No content moves, so it is quick whatever the size of the file.

| Operation | Request | Success |
|---|---|---|
| Claim the oldest message | `POST {subscription}/claim`, with optional `?wait=` | `200`, the work item, or `204` if there is nothing |
| List the work area | `GET /v1/~/work` | `200`, all work items, oldest first |
| Fetch the file | `GET /v1/~/work/{item}/content` | `200`, or `206` for a range |
| Delete it: the work is done | `DELETE /v1/~/work/{item}` | `204` |
| See who has what | `GET {subscription}/work` | `200`, all unfinished work items, whoever has them |
| Queue a message again | `POST {subscription}/messages/{id}/requeue` | `204`, and it is back in its original place, normally the front |

- Each claim makes a new work item with its own ID. If a message is queued again, the old item is gone, and its former owner gets `404`. A worker that was slow, not dead, thus learns that the job is no longer its own.
- A worker that loses the reply to a claim need not guess what happened. It looks in its work area.
- Many workers may share one account, so a render node needs no enrolment of its own. Each can add `?worker={name}` when claiming. This is only a label, to show which machine has what.
- Deleting may include `?fingerprint=`, which is then checked as for an acknowledgement.
- Deleting is safe to repeat, so a worker that loses the reply can ask again. `404` therefore always means that the job is not, or no longer, its own.
- An account that stops being a subscriber can no longer fetch what it had claimed, but can still delete it.
- Listing, fetching and acknowledging directly from a queue are for unclaimed messages: they can be listed, but must be claimed before anything else.
- If a subscription stops being a queue, work already claimed stays claimed until it is deleted or queued again.
- Claims are kept as a record of who had what, and when, after the work is finished.

**When a worker dies, its unfinished work is still in the work area,** because it never reached the last step. **[Agreed]** Panama cannot tell a dead worker from a slow one, so it does not try to recover. That is for whatever runs the workers, which can see what is claimed, by which worker and since when, and queue it again. Any subscriber to the queue may do so, and so may a channel manager.

**Panama's part is to keep the file,** so that it never has to be uploaded again. **[Agreed]** A claimed file is safe for the channel's whole `min_days`, counted from the claim. Even finished work can be queued again for as long as the file is still kept (4.6).

Unfinished work counts as pending, so forgotten work makes a subscription late in the usual way (5.1).

### 6.3 Reading without a subscription

*Stage 5.* A channel's record can say who may read it without being a subscriber, in `readable_by`. **[Agreed: any registered user, or a group, and nothing finer]**

| `readable_by` | Who may read it |
|---|---|
| `[]` (default) | Only its subscribers |
| `[customers]` | Accounts whose names begin with `customers/` as well |
| `["*"]` | Every account, **except those of groups for outsiders** (9.2) |
| `["*", customers]` | Those, and one group of outsiders |

**`*` leaves outsiders out on purpose. [Tentative]** Whoever opens a channel "to everybody" is thinking of colleagues. Giving it to outsiders means naming them.

| Operation | Request | Success |
|---|---|---|
| List | `GET /v1/{group}/{channel}/files`, with `?after=` and `?wait=` as for a subscription | `200`, everything that the channel has, oldest first |
| Fetch | `GET /v1/{group}/{channel}/files/{id}/content` | `200`, or `206` for a range |
| Fetch the newest of a name | `GET /v1/{group}/{channel}/latest/{filename}` | `200`, or `206`. The message ID is in `Panama-Message` |

- The formats are those of a subscription, so that a script for one works with the other. There is nothing to acknowledge.
- `latest` is for whoever only ever wants the current version, at an address that stays the same. To resume one of those downloads, use the ID and not `latest`, which may be another file by then.
- **To whoever does not see the whole channel,** the name of the publisher is `-` in the list, here and in the list of a subscription. Internal names are not for outsiders.
- The stage of the channel applies: a closed channel can still be read, and an archived one cannot.
- A channel manager can change `readable_by`, as they can decide who subscribes. It is in the audit log.

Everywhere in Panama, file content is sent as a download and never displayed as a page. Otherwise a published HTML file could run scripts in a visitor's browser as if it were part of Panama.

### 6.4 Errors

| Code | Meaning |
|---|---|
| `400` | Malformed request, unaccepted algorithm, or length that disagrees with the fingerprint |
| `401` | Identity missing or invalid, or certificate expired |
| `403` | Known account without permission |
| `404` | No such object, or not visible to this account |
| `409` | Staged file already published differently, offset beyond what is held, or message must be claimed first |
| `410` | Channel closed, subscription ended, or content no longer kept |
| `411` | `Content-Length` missing |
| `413` | Too large, or over the staging quota |
| `422` | Content or acknowledgement does not match the fingerprint, or a name breaks the channel's policy |
| `429` | Too many requests |
| `507` | Not enough free space |

A size limit must always produce an error. The 2024 upload code silently truncated large files and reported success, which is the worst failure this system could have.

### 6.5 Streaming uploads (reserved, not in version 1)

A separate mechanism may later accept content whose length and hash are not known in advance. **[Agreed as a possibility]** Nothing in version 1 may rule it out.

The difficulty is knowing that the content is complete. With `pg_dump | curl -T -`, HTTP shows only that `curl` finished normally. If `pg_dump` dies halfway, `curl` sees an ordinary end of input, and a truncated file looks perfect.

Staging offers an answer. The server would compute the fingerprint and return it, leaving the file staged. Publishing requires quoting that fingerprint, so it serves as the sender's confirmation. A script would do that only after checking that every command in its pipeline succeeded, and ideally that its own hash agrees.

Streamed uploads could not be declined in advance or resumed.

Drag and drop does not depend on this. A dropped file can be read twice, once to hash and once to send. Streaming would let large files start uploading immediately.

### 6.6 Utility functions

Small functions that local scripts would otherwise have to reproduce, answering according to the server's current policies and settings. Available to any account. **[Agreed]** All are under `/v1/-/util/`.

| Function | Answers |
|---|---|
| `time` | The server's clock. Needs no identity. A client whose clock is wrong may see valid certificates as expired, and this helps to diagnose it |
| `version` | Which version of Panama this is |
| `address` | Where clients transfer files. It is `transfer: address:` in the settings or, without that, the name that the request used, with the port for transfers |
| `policy` | The limits and settings that apply to the caller, one per line |
| `policy/{key}` | One bare value, such as the preferred fingerprint algorithm or the largest file allowed |
| `filename?text=` | An acceptable filename made from any text, so `Q3 report (final).csv` becomes `Q3_report_final.csv` |
| `preview?channel=&name=` | The final name a channel's naming policy would give, or why it would be refused |

Rules for adding more:

- It changes nothing, and does not read file content.
- It tells the caller nothing they could not already see.
- Answers are plain text that a shell can use without parsing.
- It is a convenience. The server enforces every policy regardless, so a script that skips these is refused, never trusted.
- A real script needs it.

## 7. Identity and security

HTTPS is not relied on for confidentiality; whoever sends sensitive data should encrypt it first (section 8). **[Agreed]** That leaves identity and tampering.

### 7.1 Ways to identify an account

Automation and people need different handling. **[Agreed]** Automation works statelessly, proving its identity on every request. People sign in once and hold a session.

| Method | For | Needs | Allowed on |
|---|---|---|---|
| **Basic** | Automation | `curl` | HTTPS, or plain HTTP from listed networks |
| **Certificate** | Automation | `curl`, and a certificate | HTTPS |
| **Stated** | Automation | `curl` | Only from places that the account's record lists |
| **Session** | People | A browser | The management port |

**Basic**

- The username is the account's full name. The password is a **secret generated by Panama**, shown once. It begins with `panama_`, so that tools which search for leaked secrets can recognise it.
- Secrets are long and random, so the server can check them quickly on every request. No cache of verified credentials is needed, unlike the 2024 design.
- `curl` can read the secret from a file, with `--netrc` or `-K`. A secret in a command-line header or `-u` option can be seen in the process list.
- Over plain HTTP, anyone watching the network can copy the secret and reuse it until it is replaced. So it is refused unless the client's network has been listed as trusted. The server's own machine always is. **A reverse proxy on that machine therefore makes every client look trusted,** so it must accept only HTTPS, or only trusted networks, itself. **An untrusted network therefore requires HTTPS.**
- **A person's own password is not accepted.** People who write scripts create a secret for the purpose, which can be revoked by itself.

**Stated**

`Panama-Account: {group}/{account}`, with no proof. The server compares where the request came from with the account's own record, `believed_from`. **[Agreed]** It is for scenario C, where the network itself is the security.

| Entry | Believed |
|---|---|
| `10.1.2.3`, `2001:db8::1` | One address |
| `10.1.0.0/16`, `2001:db8:5::/64` | A network |
| `10.1.2.17-10.1.2.56` | A range |
| `10.1.2.3 via 10.0.0.1` | What a proxy passes on for that address. Either part can be any of the above |

- **An empty list means that proof is needed.** It is empty unless an administrator fills it in, and the history shows who did. Nothing is assumed, not even 127.0.0.1.
- **It shows that the caller has an address, not who it is.** Anybody on that machine can pass for the account, as can anybody who shares its address through NAT, or can take over the address on its network.
- IPv4 and IPv6 are equal, and neither is needed. A machine that has both needs both listed, or is refused whenever it uses the other.
- The list says nothing about secrets and certificates, which are accepted from elsewhere too.
- `GET /v1/-/util/source` says where a request came from, in the same form.

**Through a proxy,** only the last address in `X-Forwarded-For` counts, because that is the one that the proxy added. Whatever is before it was written by the client. Tested: Apache and Squid add it by default, and HAProxy and nginx only if told to. If told nothing, those two pass on whatever the client wrote, and Panama cannot tell. So listing a proxy means knowing that it adds the address. `docs/guide/proxies.md` has settings that work, and a way to check.

- An address alone does not match a request that came through a proxy. Otherwise, listing the machine that a proxy runs on would let in everybody who uses the proxy.
- Only one proxy is possible. **[Tentative]**

What it cannot do, wherever it comes from: **[Tentative]**

- **Pass for an administrator or a person.** An administrator could make secrets for anybody, and a person's name in the notes should mean that person.
- **Make or revoke secrets.** A moment at the right address would then be enough to get in from anywhere, for good.
- **Come from a browser.** A web page from anywhere can point its own name at Panama, and so act from the address of the machine that shows it. The server recognises browsers by `Accept-Language`, `Origin` or `Sec-Fetch-Site`. Tested in Chrome and WebKit: a script can empty the first of these, but cannot remove it, and `curl` never sends it.
- **Disagree with proof.** If a request has both, they must be for the same account.

A refusal says where the request came from, and not whether there is such an account or why it was refused, because anybody can try names. The server's log has the reason. An account keeps its list when its channel moves to another server only if its credentials move too.

**Session**

- Signing in is `POST /v1/~/session`; signing out is `DELETE`. The browser holds a random session ID in a cookie, and the server keeps its hash, so a session can be ended at any time.
- Sessions end after 8 hours idle, or 24 hours in total. Changing a password ends all the others, and disabling an account ends them all.
- The cookie cannot be read by scripts, is never sent with requests from other sites, and is marked HTTPS-only when HTTPS is in use.
- Browsers share cookies between ports on one host, so changes made with a session must also come from the UI's own address, checked by the `Origin` header.
- Only the management port accepts sessions. Stateless requests never create one. A port that accepts only certificates accepts no sessions either.
- Like secrets, passwords and sessions are refused over plain HTTP, except from networks that are listed as trusted.

**Passwords** are only for accounts whose `kind` is `person`.

- An administrator gives somebody a **temporary password,** with `panama password` or the API. It lasts 7 days, and is good only for choosing another.
- A password has at least 12 characters. There are no rules about capitals or digits, and none expires, because such rules make people choose worse ones.
- They are stored with PBKDF2-HMAC-SHA256, at 600,000 rounds.
- **Guessing is slowed down.** After 5 wrong passwords for an account from one address, each further try waits longer, up to 15 minutes. After 30 from one address, for any accounts, so do all tries from there. An account is never locked, because then anybody could keep an administrator out.
- If nobody can sign in, `panama password --data` works on the server itself.

### 7.2 Client certificates

For organisations that require them, and anywhere HTTPS is in use. **[Agreed for version 1]** With `curl`, it takes two options: `--cert` and `--key`.

A certificate only says **who** is calling. Roles always come from Panama, never from the certificate. There are two ways to connect one to an account:

| | Issued by a CA | Pinned |
|---|---|---|
| **Suits** | Organisations with a CA, including a home-made one | A few clients, and no CA |
| **Server needs** | The CA's certificate | Nothing |
| **Account registers** | Which CA, and the certificate's subject or DNS name | The certificate itself, which may be self-signed |
| **On renewal** | Nothing to do, if the subject is unchanged | Register the new one, unless it reuses the same key |

- The suggested subject is `CN={account},O={group}`, but any subject can be registered, since existing CAs have their own conventions. Subjects are written as in RFC 4514, and must match exactly, order included.
- **Only administrators can register certificates.** They are not secret, so if accounts could register their own, one could claim another's in advance and receive its uploads.
- Each certificate, subject and DNS name can be registered only once. A certificate that matches two accounts, by its different names, is refused. One that is itself registered belongs to that account whatever its names.
- If a request has both a secret and a certificate, the secret decides. A certificate belongs to the whole connection, and a secret to the request.
- The CA is part of the registration. Otherwise, one tenant's CA could issue a certificate in another tenant's name.
- Only CAs listed for the purpose are accepted for clients. The CA that issued the server's own certificate is not assumed to be one, and a public CA should never be listed.
- A certificate restricted to other uses, such as a server's, is refused.
- **Revocation:** removing the registration takes effect on the next request. A CA's revocation list can also be loaded from a file.
- A port can be set to accept certificates only.
- A revocation list that is out of date is still used, because what it revokes is still revoked. The server's log complains daily. **[Tentative]**
- Certificates, keys and revocation lists are read again when the files change. Renewal must not depend on somebody remembering to restart the server.

**Expiry is the main hazard.** Certificates run out silently, years after whoever installed them has moved on, which is exactly the forgetfulness Panama exists to catch. So:

- Panama records when each account's certificate expires, as of the last hour, and shows it with the account's credentials. It is among what needs attention (9.1) from 30 days ahead. For its own certificates and CAs, the server's log warns daily from 30 days ahead.
- An expired certificate gets a `401` naming the certificate and the date, not an obscure connection failure. To make that possible, the server completes the connection and judges the certificate afterwards.

**Limits**

- Panama must handle HTTPS itself. A proxy that decrypts traffic on the way hides the client's certificate. Accepting a proxy's word for it is not in version 1.
- The management port does not ask for certificates unless told to, because browsers respond by interrupting people with a prompt.
- TLS 1.2 is the oldest version accepted.
- Only HTTP/1.1 is offered. With HTTP/2, `curl` does not wait for permission before sending a file, so a refused upload would no longer cost next to nothing.

### 7.3 Private CAs

Panama does not act as a CA. A private CA made with `openssl` is enough, for the server's certificate and for clients', and `examples/private-ca.sh` does it. `docs/guide/certificates.md` explains the rest. Clients need the CA's certificate to trust the server: `--cacert` in `curl`.

### 7.4 Enrolment

An account may have several active secrets and certificates, so replacement needs no downtime. All can be registered in the UI, through the API, or from a file. With a CA, 200 sites can be enrolled from one file without handling any secret.

### 7.5 What remains exposed

Over plain HTTP, an observer can read filenames, channel names, sizes and any unencrypted content. **An attacker able to alter traffic can also change it undetected,** replacing both a file and its fingerprint. Fingerprints catch accidents, not attackers. This is why plain HTTP is only for trusted networks. HTTPS prevents both.

**Never expose the management or metrics ports to the Internet.** People from outside who use a browser need another way in, which is the port for outsiders (9.3). *Stage 5.* Limits on it:

- Connections that do nothing are closed: after 30 seconds without a complete request, and after two minutes in which no content moves. That applies on every port, and is built.
- An account of a group for outsiders has at most 4 transfers at once (`transfers_per_outsider`). Any more get `429`, with `Retry-After`.
- Guessing passwords is slowed down as everywhere (7.1). Secrets are too long to guess.
- Limits by address, and on bandwidth, are left to a proxy or firewall in front, which does that better. **[Tentative]**

## 8. Encrypted payloads

**Encryption is the responsibility of the people exchanging the files. [Agreed]** Panama only routes data, so the choice of tool is theirs: GPG, a zip file with a password, `openssl`, or anything else. Panama does not know or care whether a file is encrypted, and never handles keys or passwords.

Panama helps in two ordinary ways:

- A channel's description of its content and format (3.1) is the place to say how the files are encrypted, and whom to ask for access. It must never contain the password itself.
- Public keys are just files. They can be published in a channel like any others.

Encryption tools or advice might be offered separately one day, but nothing in Panama will depend on them.

Two consequences for users:

- Encrypting the same file twice usually gives different results, so encrypted files are rarely deduplicated.
- Filenames, sizes and descriptions are not hidden.

## 9. Management

### 9.1 One API, three ways in

- **The management API does everything.** The UI is an independent web app that uses it and has no private abilities. **[Agreed]**
- **An event feed** lists everything that happens, readable from any earlier point, so other programs can send notifications or raise tickets.
- **The browser UI** is where most administration happens in scenario B. **[Agreed]** It is at `/` on the management port. All its assets are built into the server, so it works on an air-gapped network. `management: ui:` in the settings turns it off, or replaces it with a directory of files.
- **It opens with what needs attention,** in sentences, the most urgent first, from `GET /v1/-/attention`. Before that, it says what is waiting for whoever is looking. Addresses in it have the layout of the API, such as `/#/isp-ops/frobnicator-logs/subscriptions/billing`, so that an alert can link to the page about it.
- **It can create and change every kind of record,** and offers people only what they may do. Moving channels between servers is left to the command line. An edit sends only the fields that somebody changed, so that the record of who changed what stays true. Whatever cannot be undone asks first, and says who or what it affects.
- **Secrets and temporary passwords are shown once.** A secret can be saved as a file for `curl`.
- **A page about a subscription says when it is out of date,** and offers to show it again. It does not do that by itself, because somebody may be writing in it. Nor does it ask for the list of files, because that goes on record as a sign of life (5.1), and a forgotten browser is not one.
- **An account's page shows everything it has a part in,** in any group, because that is what would suffer if it were disabled.
- **It also handles files.** To upload, it must hash the file first; browsers' built-in hashing needs HTTPS and the whole file in memory, so the UI carries its own.
- **A file is sent as soon as it is chosen, and published only when somebody says so.** Uploads go on while they look at other pages, and by themselves after a lost connection. After closing the browser, choosing the same file again goes on from where it was. They end when that person signs out.
- **To mark a file as collected, somebody gives the browser the file that they saved.** It is not sent anywhere: the browser works out its fingerprint. A page cannot see what became of a download, so a button that said "I have it" would record a guess, and that is what 6.1 rules out. Files are matched by content, because browsers change names.
- **Work can be taken, finished and put back by hand,** and whoever collects from a queue sees who has what.
- **A file:** `panama apply {file}` creates or updates groups, channels, publishers, subscriptions and accounts. It is a client of the API, so it works from anywhere that can reach the management port. It changes only the fields that the file mentions, so applying the same file twice changes nothing. Whatever is missing from the file is never removed: it is counted, and `--unlisted` names it. **A certificate that the file leaves out, of an account whose certificates it lists, is always named,** because correcting one in the file adds another, and the old one goes on working. `--dry-run` says what would happen. `examples/frobnicator.yaml` shows the format.

**Everything that happens is an event,** recorded in the same transaction as the change itself, so neither exists without the other. There is one log, read in two ways:

- **The event feed** (`/v1/-/events`, or `/v1/{group}/-/events`) has all of it, oldest first. A reader keeps its place, and can wait for more. Besides what people do, it has what comes about because time passes: a subscription that is late, or back; a publisher that is overdue; a review that is due. Panama looks for those every minute.
- **The audit log** (`/v1/-/audit`, or `/v1/{group}/-/audit`) has only what somebody is answerable for, newest first: who, what and when, and what was there before.

Collecting and acknowledging are not events, because there would be too many. The history of each message has them (5.6). Events are kept as long as the records of messages (`record_days`).

### 9.2 Roles

Access is role-based, with at least these four roles; publisher and subscriber are specific to a channel. **[Agreed: a sketch, with details to be settled]**

| Role | Applies to | Can |
|---|---|---|
| **Administrator** | The server | Everything |
| **Channel manager** | One group | Create, change and close its channels; add, change and end publishers and subscriptions; silence alerts; withdraw messages; see the group's accounts, roles, events and audit log |
| **Group administrator** *(stage 5)* | One group | Create its accounts, and look after them. Nothing else |
| **Publisher** | One channel | Publish to it, and withdraw its own messages |
| **Subscriber** | One channel | Collect from it |
| **Viewer** *(stage 5)* | The server, or one group | See channels and their records, add notes, and follow events other than those about accounts |

- **An account is a person or a system, and either can hold any role.** A person can publish a report from the browser, and a script can manage channels. Scenario C depends on the second.
- Roles add up. Nothing takes permission away, so "why can this account do that?" always has a direct answer.
- Permission is checked when each action happens. An upload staged before a role was removed cannot be published afterwards.
- The first administrator is created on the server itself, with `panama init`. The last one cannot be removed or disabled. If every administrator's secret is lost, `panama secret --data` creates one on the server.
- Only administrators can create accounts, issue credentials, and grant roles, except for what a group administrator can do. A channel manager cannot make another. Managing a channel does not include collecting from it, though a manager can add itself to a subscription, which leaves a record.
- Until stage 5, everyone who can sign in sees every channel and relation. The viewer role cannot be granted until then, because it would mean nothing.
- Administrators are unrestricted, but their actions still go into the audit log, including reading a file's content.

**Being a publisher or subscriber means having a record (section 3).** Creating the record grants the role, and ending it removes the role. There is no permission without a stated purpose and contact, so no hidden access can accumulate.

**Groups:** a group is a tenant or an organisational unit, and the top level of every name (2.2). Groups do not nest. A channel manager's authority stops at the group's edge. A simple installation has one group, named during `panama init`.

**Group administrators.** *Stage 5.* An organisation can have its own sign-up page, which creates accounts through the API. **[Agreed]** That page faces the public, so the secret that it holds has to be worth little. A group administrator **can,** in its own group:

- create accounts, and change their title, team and contact
- give a person a temporary password, and make and revoke secrets
- disable an account, and enable it again
- see those accounts, and what was done to them

It **cannot:**

- **Touch an account that has been granted any role:** administrator, channel manager, group administrator or viewer. It gets `403`. Otherwise it could reset the password of an administrator who belongs to its group, and take over the server
- Grant roles, or make anybody a publisher or subscriber
- Register certificates, or fill in `believed_from`. Either can claim to be somebody else (7.2)
- Raise a staging quota, or go beyond the group's `max_accounts`, which stops a sign-up page that is being abused from making accounts for ever

**Whoever makes a group's accounts can get at whatever those accounts can,** by giving itself a password for one. That is not a flaw that could be mended. So a group with a sign-up page should have nothing in it but the accounts that the page made.

The name promises more than the role gives: somebody who should run a whole group needs to be a channel manager as well. The UI says so where the role is granted.

**What each account sees.** A group is **visible** or **private,** and separately, it can be a **group for outsiders** (`outsiders`), whose accounts belong to people who are not colleagues. *Stage 5.* Only administrators set either.

| An account | In a visible group | In a private group |
|---|---|---|
| Of that same group | Everything | Everything |
| Of another group | Everything | Only what it has a part in |
| **Of a group for outsiders** | Only what it has a part in | Only what it has a part in |

- **For outsiders, every group is private, and that includes their own.** So one customer cannot see another. Marking the one group that has outsiders in it is safer than having to remember to make every other group private, today and in every year to come. **[Tentative]**
- Roles add to this: a channel manager or viewer of a group sees all of it.
- **What it has a part in** is a channel that it publishes to, subscribes to, or may read. It sees that channel's name, title, purpose, content, retention, stage and notice, and its own relations. It does not see who else publishes or subscribes, the notes, the teams and contacts, or the history.
- Everything else does not exist: requests get `404`, not `403`, and it is missing from every list.
- An account for outsiders cannot subscribe itself to anything, and can be granted no role but group administrator. That is so that a sign-up page's own account can be one of them.
- **The upload shortcut** (4.5) must not tell one of them what another has. For outsiders it looks only at what the same account has sent. `upload_shortcut: server` cannot be combined with private groups or outsiders: whichever comes second is refused.

A channel is either **open** (any account that can see it may subscribe itself, by filling in the record) or **managed**, which is the default. This controls access; it is not acceptance of terms. Whoever subscribes itself can sign up no other account, and only a manager can change the record afterwards.

### 9.3 Ports

Transfer, management and metrics each have their own port. The management port also offers the transfer operations, so that people can upload, publish and download in the browser. The transfer port offers a few things that automation needs for itself: utilities, who it is, and replacing its own secrets.

**A port for outsiders.** *Stage 5.* People from outside need the browser UI, and that is on the management port, which must never face the Internet. So there is a fourth port, `outside`, off by default. **[Tentative]**

- It accepts only accounts of groups for outsiders. For anybody else it is as if the account did not exist, so that a stolen administrator's secret is of no use from the Internet.
- It offers the transfer operations and the UI, and nothing that administers anything.
- It needs HTTPS, or `plain_http: true`, as the management port does.
- An organisation's sign-up page does not use it. That is a program on a web server inside, and goes to the management port.

Requests to change something that a browser says came from another web site are refused on every port. Browsers remember Basic credentials, and would otherwise attach them.

| Management mode | Certificate | Use |
|---|---|---|
| **Local only (default)** | None | Listens on localhost; remote administrators use an SSH tunnel |
| **Plain HTTP** | None | A trusted network. Must be explicitly enabled, and shows a permanent warning |
| **HTTPS** | Supplied by you | Wherever a certificate is available |

Panama must be fully usable without a certificate. No core UI function may depend on browser features restricted to HTTPS pages. In plain HTTP mode, anyone able to watch the network can steal an administrator's session.

### 9.4 Configuration file

`panama init` writes `panama.yaml`, with every setting explained, into the data directory. It covers what belongs to the machine (addresses, trusted networks, free space) and the server's limits. A misspelt setting stops the server from starting. Changes need a restart, except to the contents of certificate files.

The file is the only place to change settings; `/v1/-/settings` shows them. If changing one of them through the API becomes important, the database will be able to override the file. **[Agreed]**

### 9.5 Copies, and moving to another server

None of these includes the files that people sent, apart from those that `fill` copies. `docs/guide/moving.md` has the procedures.

| Command | What it does |
|---|---|
| `panama dump` | Copies all records and settings of a server, as they are at one moment, while it runs |
| `panama restore` | Makes a new server of that, which then finds out which files it has |
| `panama export` | Writes one channel, and the groups and accounts it needs, as JSON |
| `panama import` | Creates it on another server, or only says what it would do (`--dry-run`) |
| `panama fill` | Copies the files that are still owed and are not there yet, from the old server to the new. It can be repeated |

- **A channel moves in the open.** It is deprecated, closed, copied, opened on the new server and archived on the old one, whose errors then say where it went. Clients must change the address that they use.
- **Nothing is lost, but something can arrive twice:** whatever somebody collects from the old server after the export is offered again by the new one.
- What a channel has is all restored, or nothing is. Groups and accounts that exist already are left as they are, and **are assumed to be the same party.**
- Hashes of secrets are included only if asked for. Then clients can keep their secrets.
- Deadlines are not extended by moving.
- Only administrators can do any of this, and it is all in the audit log, except for `panama dump`, which needs access to the server's own disk.

### 9.6 Help

**Panama documents itself. [Agreed]** Whoever has a question has the browser open, and not the repository.

- **The guide is in the browser,** under "Help": how to collect, how to publish, how to look after channels, how to run a server, and what each word means. It is about tasks. This specification is not in it.
- **Every page explains itself.** Under each field is what to put there and what follows from it, unless that is obvious. Words such as "Late" are explained beside where they are used. Each page links to the part of the guide that is about it.
- **The page of a subscription or publisher has commands to paste into a script,** with the address of this server and the right names in them.
- **There is a reference of the API,** made from `api/openapi.yaml`. What is only planned is left out.
- **There is one copy of everything.** The guide is Markdown in `docs/guide`, which can be read in the repository too, and is built into the program. The commands on a page, and the meanings of words, are taken from it.
- **The help needs no identity,** on either port, because somebody who cannot sign in may need it the most. **[Tentative]** It is the same on every server, and says nothing about this one. The commands with names in them are only for those who are signed in.
- **What it says is tested.** `test/guide.py` runs its commands, in order, against a real server. Other tests follow every link, check every settings file that it shows, and fail if a field has no explanation.

### 9.7 The public directory

*Stage 5.* **Panama does not serve files to strangers. [Agreed]** It keeps a directory of the files that are public, and something made for the purpose, such as nginx, serves that.

```yaml
public:
  directory: /srv/panama/public    # empty means that there is none
  group: www-data                  # which may read the files
```

Only an administrator can make a channel `public`, because it cannot be taken back once somebody has the files. **[Tentative]**

```
{directory}/{group}/{channel}/files.txt               ID, fingerprint, time and name of each file, oldest first
{directory}/{group}/{channel}/{id}/{filename}         one file
{directory}/{group}/{channel}/latest/{filename}       the newest of that name
```

**The files are hard links to Panama's own. [Agreed in principle]** They take no more space, and appear at once, however large they are.

- **The directory has to be on the same filesystem as the store,** and the server tries that before it starts. Elsewhere, the agent can keep a copy (9.8).
- **Panama makes the links, and removes them.** When a file expires, is reclaimed or withdrawn, its public names go first, and then its place in the store. If the channel stops being public, or is archived, they all go.
- **The catalogue decides, and the directory follows.** Everything in it is compared with the catalogue when the server starts, and every hour, and put right: what is missing is linked, and what should not be there is removed. So nothing else may be kept there.
- `files.txt` and `latest` are replaced in one step, so nobody sees half of one.
- **Links share their permissions.** A public file becomes readable by `group`, in both places. The store's own directories stay closed, so nobody gets to it there. The user that runs Panama has to be a member of `group`, or the system does not let it do this.

**The link count is a check on Panama itself. [Agreed in principle]** Once Panama has removed every name that it knows of, no link should be left. If one is, somebody made it, perhaps with `cp -al` for a backup:

| Why the file was to go | What Panama does |
|---|---|
| **`max_days`, or it was withdrawn** | **Empties the file,** and then every link to it is empty. It was a duty that the file should be gone |
| **Only to make room** | Leaves it, and passes it over from then on. Emptying it might destroy a backup that somebody relies on, and no duty demands that |

Either way there is an event, and it is among what needs attention. Emptying is the last resort, because a web server would hand out the empty file as if it were the real one, and cut off whoever is halfway through it.

**Whether anybody reads it** is for the web server's logs to say. Panama knows one thing: the filesystem notes when a file was last read, whichever name was used. So a public channel shows **when a file of it was last read from outside.** For that, Panama does not disturb the time when it reads files itself.

- It is right to about a day, on most systems. Where the filesystem is mounted with `noatime`, or is not on Linux, it is unknown, and Panama says so.
- Crawlers and backups count as well. If two public channels have the same file, both show it as read.

**For the web server:** it should use a name of its own, not that of Panama's UI, and send everything as a download. Otherwise a published HTML file could act as a page of Panama. A tested example for nginx comes with this stage.

### 9.8 The agent

*Stage 6.* When something is published, something else may have to happen. **[Agreed]** The **agent** does that: `panama agent`, the same program, running on the machine where the action belongs, for whoever wants it.

```yaml
servers:
  here: {url: "https://panama.example:8480", curlrc: /etc/panama/loader.curlrc}
  dmz:  {url: "https://dmz.example:8480", curlrc: /etc/panama/dmz.curlrc}
actions:
  - on: here:lab/results/loader
    run: [/usr/local/bin/load-results, --quiet]
  - on: here:lab/results/ci
    call: https://ci.example/hooks/results
    headers_file: /etc/panama/ci.headers
  - on: here:lab/results/dmz
    forward: dmz:public/results
```

**Every action belongs to a subscription. [Tentative]** That is what makes it dependable, and visible:

- **It is on record,** with why, and whom to ask, like everything else that depends on a channel.
- **Nothing is lost.** The file stays owed until the action has worked. If the other end is down for a day, the agent goes on from there.
- **If it stops, somebody notices,** because the subscription becomes late.
- The agent needs nothing from the server but the API that any client has. It asks and waits, so it needs no open port, and works from behind a firewall.

**It is told what to do in a file on its own machine, and not in the browser. [Agreed]** If the API could set up a script, every channel manager could run commands on that machine. If it could set an address to call, they could make the server send requests to places that only the server can reach. The server also has no secrets that it could use elsewhere: it keeps only hashes.

| Action | What it does | It has worked when |
|---|---|---|
| **`run`** | Fetches the file, checks it, and runs a program | the program ends with 0 |
| **`call`** | Sends a small JSON `POST` that says what was published. It does not contain the file | the reply is any `2xx` |
| **`forward`** | Copies the file to a channel of another Panama | that server has published it |

Then the agent confirms the file, and not before.

- **An action can happen twice,** if the agent dies between doing it and confirming it. Whatever it runs or calls gets the message ID, by which to tell.
- **Oldest first, and one at a time.** One that fails is tried again later, up to an hour apart, and does not hold up the rest. So the order is not promised. To do several at once, make the subscription a queue, and run several agents.
- When something has failed for an hour, the agent adds one note to the subscription, with the reason, for whoever looks into it.
- `panama agent --check` tries everything short of the actions themselves.

**`run`:** the program gets `PANAMA_FILE`, `PANAMA_CHANNEL`, `PANAMA_MESSAGE`, `PANAMA_NAME`, `PANAMA_FINGERPRINT`, `PANAMA_PUBLISHER` and `PANAMA_PUBLISHED` in its environment. No shell is involved, so a name cannot be taken for a command. The file is deleted afterwards. A program that takes longer than `timeout`, an hour unless changed, is stopped, and that is a failure. **Email is a script. [Agreed]**

**`call`:** the headers, which may have a secret in them, are in a file of their own. Redirects are not followed. What gets the call can fetch the file with an account of its own.

**`forward`:** the other server sees an ordinary publisher. A file that it has already is not sent, and a broken transfer resumes. **[Agreed: one Panama can push to or pull from another]** Pushing and pulling are the same action, and differ only in which of the two machines the agent runs on.

- **Each copy says what it is a copy of,** with `origin`: the ID of the first message, however many servers it has been through. **A channel takes each original only once.** A repeat gets the message that is there already. So nothing arrives twice, and if two servers forward to each other, it stops after one round.
- **Withdrawing a file does not withdraw its copies,** and a copy has the deadline of the channel it is in, counted from when it arrived. So the agent refuses to forward from a channel with a `max_days` to one that has none, or a longer one, unless the action has `may_keep_longer: true`.

**Later parts of the same stage:**

- **`mirror`** keeps a copy of a public directory (9.7) elsewhere: in a directory, or on an nginx that accepts `PUT` and `DELETE`. It compares everything once a minute, instead of doing one thing for each file, so what expires or is withdrawn is removed too. It reads through a courtesy subscription, which has nothing to confirm.
- **`events`** does `run` or `call` for events such as `subscription.late`, for organisations without a metrics system. It follows the event feed, so its account has to be a viewer. These belong to no subscription, and so **nobody notices if this stops.** Metrics remain the better way (section 10).

## 10. Metrics

All major functions expose metrics in OpenMetrics format **[Agreed]** at `/metrics`. The port defaults to localhost because the labels reveal names. A tenant can read metrics for its own group at `/v1/{group}/-/metrics`, using Basic authentication, which Prometheus supports. **Every channel, publisher, subscription and account label below is accompanied by a `group` label.**

| Metric | Type | Labels |
|---|---|---|
| `panama_messages_published_total` | counter | channel, publisher |
| `panama_published_bytes_total` | counter | channel, publisher |
| `panama_publisher_last_publish_timestamp_seconds` | gauge | channel, publisher |
| `panama_publisher_overdue` | gauge, 0 or 1 | channel, publisher |
| `panama_channel_subscriptions` | gauge | channel |
| `panama_deliveries_acknowledged_total` | counter | channel, subscription |
| `panama_deliveries_missed_total` | counter | channel, subscription |
| `panama_fetched_bytes_total` | counter | channel, subscription |
| `panama_ack_mismatches_total` | counter | channel, subscription |
| `panama_subscription_pending_messages` | gauge | channel, subscription |
| `panama_subscription_claimed_messages` | gauge | channel, subscription |
| `panama_subscription_oldest_claimed_timestamp_seconds` | gauge | channel, subscription |
| `panama_subscription_pending_bytes` | gauge | channel, subscription |
| `panama_subscription_oldest_pending_timestamp_seconds` | gauge | channel, subscription |
| `panama_subscription_last_ack_timestamp_seconds` | gauge | channel, subscription |
| `panama_subscription_last_seen_timestamp_seconds` | gauge | channel, subscription |
| `panama_subscription_late` | gauge, 0 or 1 | channel, subscription |
| `panama_subscription_missing_data` | gauge, 0 or 1 | channel, subscription |
| `panama_subscription_first_loss_timestamp_seconds` | gauge | channel, subscription |
| `panama_subscription_silenced` | gauge, 0 or 1 | channel, subscription |
| `panama_subscription_review_due` | gauge, 0 or 1 | channel, subscription |
| `panama_channel_visitors` *(stage 5)* | gauge, in the last 30 days | channel |
| `panama_visitor_fetched_bytes_total` *(stage 5)* | counter | channel |
| `panama_public_last_read_timestamp_seconds` *(stage 5)* | gauge | channel |
| `panama_storage_linked_files` *(stage 5)* | gauge: files that something else has a link to | none |
| `panama_messages_withdrawn_total` | counter | channel |
| `panama_staging_files`, `panama_staging_bytes` | gauge | account |
| `panama_staging_oldest_timestamp_seconds` | gauge | account |
| `panama_staging_expired_total` | counter | account |
| `panama_integrity_failures_total` | counter | none |
| `panama_storage_damaged_files` | gauge | none |
| `panama_build_info` | gauge, always 1 | version |
| `panama_clock_jump_seconds` | gauge | none |
| `panama_auth_failures_total` | counter | reason |
| `panama_client_certificate_expiry_timestamp_seconds` | gauge | account |
| `panama_server_certificate_expiry_timestamp_seconds` | gauge | port |
| `panama_storage_used_bytes`, `panama_storage_free_bytes`, `panama_storage_floor_bytes` | gauge | none |
| `panama_storage_reclaimable_bytes` | gauge | collected (`yes` or `no`) |
| `panama_reclaimed_bytes_total` | counter | none |
| `panama_http_request_duration_seconds` | histogram | operation, code |

- Filenames, message IDs, contacts and client-supplied text must never be labels.
- A timestamp with no value yet is omitted, not reported as zero.
- A tenant's own metrics leave out accounts, and everything about the server.
- What Panama records (messages, bytes published, acknowledged and missed) counts from the beginning. The rest (bytes fetched, failures, requests) counts from when the server started, as Prometheus expects.
- **Recommended: an agent on the same machine collects the metrics, and pushes them to storage.** The metrics port then never leaves localhost. `docs/guide/metrics.md` explains, with VictoriaMetrics as the example. **[Agreed]**
- `examples/prometheus-rules.yaml` has alert rules. They contain no thresholds for lateness, because each channel and publisher already says what is normal. A rule can link to the page in 3.3 with an annotation such as `https://panama.example:8481/#/{{ $labels.group }}/{{ $labels.channel }}/subscriptions/{{ $labels.subscription }}`. An example Grafana dashboard is to come.

## 11. Implementation

- One server, written in Go, delivered as a single binary. It never contacts the Internet on its own.
- **The program knows which version it is:** the release, or else the time and commit it was built from, with `+dirty` if there were changes that nobody had committed. `panama version` says so, and so do the log when it starts, the metrics, and `/v1/-/util/version`. Strangers are not told.
- State in SQLite and content on a local filesystem, both behind replaceable modules. **[Agreed in principle]**
- The management API is described in an OpenAPI document, written before the code.
- A black-box conformance suite tests a running server over HTTP, without knowledge of its internals. *Not built yet:* `client/test.sh` does so for the main paths only.
- A reference shell client, `panama.sh`. Python and Node clients follow later if wanted.

### 11.1 Build order

`docs/ROADMAP.md` says what exists now, and what else might be built.

Each stage is usable, tested, and small enough to review. Scenario B leads, being closest to the original problem.

1. **One flow, end to end.** Too large to review at once, so in six parts:
   1. Catalogue and content store, with crash safety and their shared test suites. *Done.*
   2. Staging, resume and publish, with Basic authentication. *Done.*
   3. List, fetch and acknowledge, including waiting for something to list. *Done.*
   4. The part of the management API that creates groups, channels, publishers, subscriptions and accounts, with `panama init`, `panama apply`, a configuration file, staging quotas and the utility functions. *Done.*
   5. Work queues: claiming, work areas and queueing again. *Done.*
   6. HTTPS and client certificates. *Done.*
2. **Visibility,** in four parts:
   1. Noticing silence: retention, health, overdue publishers, notes, reviews, following up, impact and metrics. *Done.*
   2. Endings: withdrawing messages, ending publishers and subscriptions, the stages of a channel, the history of messages, pruning old records, the integrity scan, and a guaranteed minimum and maximum retention. *Done.*
   3. Control: roles, the audit log and the event feed, noticing when the clock jumps, dumping and restoring, and moving channels between servers. *Done.*
   4. Naming policies, limits on size, channels that are open to subscribers, and seeing the settings. *Done.*
3. **Browser UI,** in three parts. *After these, scenarios B and D are served.*
   1. Signing in, what needs attention, looking at channels and their record, and the follow-up page. *Done.*
   2. Changing records: groups, accounts, channels, publishers, subscriptions, roles and credentials; and the audit log. *Done.*
   3. Files: uploading, publishing, downloading, withdrawing, and work from queues. *Done.*
4. **Stated identity,** believed from the addresses that an account's record lists. *Scenario C. Done.*
5. **Outsiders and the public,** in four parts. *After these, scenario A is served.*
   1. Private groups, groups for outsiders, and the viewer role (9.2). First, because every other part can let outsiders in.
   2. Group administrators (9.2).
   3. Channels that can be read without a subscription (6.3), visitors (5.3), and the port for outsiders (9.3).
   4. The public directory, and checking link counts (9.7).
6. **The agent,** in three parts (9.8):
   1. `run` and `call`.
   2. `forward`, and `origin`.
   3. `mirror` and `events`.

## 12. Tentative decisions

Adopted for now. **[Agreed]** The last column is what would show that a decision is wrong.

| # | Decision | Reconsider if |
|---|---|---|
| 1 | Basic authentication over plain HTTP works only from networks listed as trusted | Administrators routinely list every network to make things work |
| 2 | Local accounts only; OIDC or LDAP can be added as a module | People leave and their accounts linger |
| 3 | A new subscription, courtesy or not, gets no backlog unless it asks for one | People keep ending subscriptions to make them again with a backlog |
| 4 | Designed for 100 GB per file and 1 TB per day | Real volumes approach half of either |
| 5 | One server, no failover | An outage loses data that senders could not hold and retry |
| 6 | Administrators can read file contents, and every read is audited | A tenant objects, or the audit log shows it is never needed |
| 7 | Uncollected files can be deleted to make room, once their minimum retention is over | Publishers are refused less often than subscribers lose files |
| 8 | Uploads to staging and publishing are separate requests | Staging fills with files that scripts never published |
| 9 | No signed requests; the design is kept in `docs/SIGNING.md` | Clients must cross an untrusted network but cannot use HTTPS |
| 10 | Claimed work is never queued again automatically | Those who run workers keep having to write the same recovery script |
| 11 | Being believed without proof is never for administrators | Whoever runs an isolated network has to keep a secret for one machine only to manage Panama, and it gets in the way |
| 12 | Panama can be told of one proxy on the way, and no more | Somebody has two, and cannot make the first pass on what it was told |
| 13 | The help and the description of the API can be read without signing in | Somebody minds that strangers can tell which program this is, and roughly which version |
| 14 | Outsiders are marked by their group, and see nothing that was not opened to them | One organisation's people are insiders for some groups and outsiders for others |
| 15 | `*` in `readable_by` does not include outsiders | Administrators keep being asked why customers cannot see a channel that is open to everybody |
| 16 | A group administrator can do nothing to an account that holds a role | Those who run a group keep having to ask an administrator to reset a manager's password |
| 17 | Visitors are recorded, though they did not say why they read a channel | People object to it, or nobody ever looks |
| 18 | Only administrators make a channel public | They approve everything without looking |
| 19 | Outsiders have a port of their own | Every installation puts a proxy in front that could do the same |
| 20 | Files past a deadline are emptied if something else links to them | Somebody loses a copy that they had a right to |
| 21 | Actions are set up on the agent's machine, never in the browser | People run an agent only to call one address, and want a form for it |

### 12.1 Expensive to change later

Most of this specification can change behind the scenes. These three are built into other people's scripts, so experience will come too late to change them cheaply. They deserve the closest review **before** the first real client:

1. The URL layout (6.0), and from stage 5, that of the public directory (9.7), which strangers will have links to
2. The rules for names, and their permanence (2.2)
3. The fingerprint format (4.5)

The defence for all three is the version prefix: a changed form would be `/v2/`, with `/v1/` kept running beside it.

### 12.2 Still open

Which licence? The 2024 introduction said open source. This needs an answer before anything is published.

**Can a person be erased?** Accounts are permanent (2.2), and the audit log keeps what their records used to say. With a sign-up page, some of that will be about members of the public, and the law may give them a right to be removed. Before stage 5 is used for that, there has to be a way to empty an account of everything personal, the audit log included, and leave only a name that means nothing. A sign-up page can help by not using real names in account names.

## Appendix A: what has been tested

The first tests were on 2026-12-23 and 24 against throwaway Go servers, using curl 8.5.0, OpenSSL 3.0.13, `dash` and `bash`. **Nothing has been tested on old systems yet,** which is where it matters most. Stages 5 and 6 do not exist yet. `docs/ACCEPTANCE.md` is the plan for testing the rest. The browser UI has been tested in Chrome, and more briefly in WebKit 2.52, the engine that Safari uses, on Linux. It has not been tested in Firefox, nor in Safari itself.

| Test | Result |
|---|---|
| Transfer, list, fetch and acknowledge a 1 GiB file (before staging was added) | Identical copy; server peaked at about 11 MB of memory |
| Publish an empty file | Accepted |
| Upload cut off, then resumed | Continued from the right place; identical copy |
| Partial or staged file | Not visible to subscribers until published |
| Publish to two channels, one not permitted | Neither received it |
| Repeat a publish | Original message IDs returned, nothing duplicated |
| Stage and publish the same content again | New message, no content sent |
| Plain `curl -T` of a 400 MB file already held | Declined with 0 bytes of it sent; about 2.7 MB if `curl` is told not to wait |
| Same file from a different account, outside the shortcut's scope | Not told it is held; uploaded in full |
| Length or algorithm unacceptable | Refused with 0 bytes sent |
| Send and list with plain `curl` and a `.netrc` file | Works; the secret does not appear in the process list |
| Resume onto a damaged partial | Refused; the next attempt succeeded from the start |
| Download resumed partway | Identical copy |
| Acknowledge with the wrong hash | Refused, still pending |
| Content that does not match its fingerprint | Refused, not published |
| Full cycle with resume over HTTPS, using a certificate from a home-made CA | Works; identical copy |
| Renewed certificate, same subject | Accepted with no change on the server |
| Pinned self-signed certificate, no CA | Accepted; a different one with the same subject refused |
| Certificate from another CA with the right subject, or one meant for servers | Refused |
| Expired certificate, over TLS 1.2 and 1.3 | Refused, with a message naming it and the date |
| Metrics read by the parsers of Prometheus and of its Python client | Accepted by both |
| Metrics collected by vmagent, pushed to VictoriaMetrics and watched by vmalert, v1.159.0, on 25 December 2026 | All arrived. What was collected while storage was stopped arrived afterwards. `PanamaDown` noticed when Panama was killed, and `PanamaVanished` when vmagent was too. Prometheus's own engine agreed about each rule, on made-up data |
| Each example alert rule evaluated by Prometheus's own engine, on made-up data | Each fires for the case it is for, and no other |
| Break the connection of an upload while the disk is busy, 40 times, in Chrome | At first, at least 8 of them lost most of what had arrived: Chrome had sent the request again by itself, from the beginning. Now none does |
| Follow the guide from an empty directory to a channel moved between servers, with its own commands | All of them work |
| Fetch a hard-linked file through nginx 1.24, on ext4 with `relatime` | Refused until the file's group could read it. The time of last reading changed in the store too; a `HEAD` request, or reading with `O_NOATIME`, did not change it |
| Remove one of two links; empty a file that has two | Removing one freed nothing. Emptying it freed the space, cut off a download that was under way, and nginx then sent an empty file with `200` |
| `PUT` and `DELETE` to nginx 1.24 | Both work. A `PUT` that was cut off left nothing visible |
| Four processes race for 2,000 linked files, by link and unlink, and by rename | Each had exactly one winner, both ways. By default, Linux refuses to let one user link to another's file that it cannot write to; renaming is allowed |
