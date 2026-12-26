# Roadmap

**As of 2026-12-26.** What exists, what has been designed but not built, and what is only an idea.
The [specification](SPEC.md) says how each thing works; this says whether it is there.

| | |
|---|---|
| **Built** | Stages 1 to 4 |
| **Next** | Acceptance testing, by the [plan](ACCEPTANCE.md) |
| **Then** | Whatever that shows to be wrong, and after it, notifications and stage 5: public access |
| **Used for real** | Never, by anybody |

| Scenario | |
|---|---|
| **A. Public-facing** | Not yet. Needs stage 5 |
| **B. Internal, between teams** | Built |
| **C. Isolated, system to system** | Built |
| **D. Collection from remote sites** | Built |

## Built

"Built" means that it has automated tests and was reviewed before it was merged. It does not mean
that anybody has relied on it.

| Stage | What it gives | Specification |
|---|---|---|
| **1. One flow** | Staging, then publishing, all or nothing, to several channels at once. Resuming after a break. Not sending what is there already | 4.1, 4.2, 4.5 |
| | Collecting: list, wait for more, fetch, and confirm by fingerprint | 6 |
| | Work queues: claim, finish, and queue again | 6.2 |
| | Management API, `panama apply`, settings in a file, staging quotas | 6.6, 9.1 |
| | Secrets, HTTPS, and client certificates with revocation | 7 |
| **2. Visibility** | A record of who, why and whom to ask, for every publisher and subscription. Notes and reviews | 3 |
| | Subscriptions with or without a backlog of what was there already, and courtesy subscriptions that only look | 5.1 |
| | Late, missing and overdue are noticed. Following up, and impact before turning something off | 5 |
| | Guaranteed and maximum retention. Making room when the disk fills | 4.6 |
| | Withdrawing messages, ending relations, and closing channels in steps | 4.4, 5.4, 5.5 |
| | Roles, audit log, event feed, metrics, example alert rules | 9.1, 9.2, 10 |
| | Integrity scan, and suspicion of clocks that jump | 4.5, 4.7 |
| | Dump, restore, and moving a channel to another server | 9.5 |
| | Naming policies, limits on size, channels that anyone may join | 2.3, 9.2 |
| **3. Browser** | All of the above but moving, copying and changing settings. Uploads that resume by themselves | 9.1 |
| | Help in the browser: a guide, an explanation of every field, commands with the right names in them, and an API reference | 9.6 |
| **4. Stated identity** | Clients believed by their address, or by their address and one proxy | 7.1 |

`curl` is enough for all transfers. `client/panama.sh` makes that shorter.

## Designed, but not built

### Stage 5: public access

**Being redesigned, 2026-12-26.** The specification still has the earlier design, in which Panama itself
served files to strangers. That is dropped. There are two kinds of public access instead:

| | What | State |
|---|---|---|
| **For anybody** | Panama fills a **public directory** with hard links, and something made for the purpose, such as nginx, serves it. Files that expire or are withdrawn are removed from it. A copy on another machine is a job for the agent, below | Direction set, not designed |
| **For anybody with an account** | A channel that any account may read, or any account of certain groups. There is no subscription, and nothing to confirm | Direction set, not designed |
| **Accounts made by another program** | Panama has no public sign-up. An organisation can have its own, which creates accounts through the API. That works today, but only with an administrator's secret, so it needs **a role that can do only this,** in one group | Direction set, not designed |
| **Private groups** | To outsiders, they and all in them do not exist | Designed (9.2). Needed as soon as outsiders have accounts |
| **The viewer role** | See everything in one group, or on the server, and add notes. Pointless until groups can be private | Designed (9.2) |

Dropped with the earlier design: addresses under `/public/`, counts of anonymous requests, and limits on
abuse by strangers. All of these become the web server's business.

### Notifications

**Wanted, 2026-12-26, and not designed.** When something is published, other things may have to happen:

- **An HTTP request** to some address. This should be general enough for one Panama to notify another, and
  to push files to it or pull them from it
- **A script**
- **Email,** which is probably best left to one of those two

**An agent does this,** which is a separate program on a machine of whoever wants it. It uses the API as any
client does, and is told what to do in a file there, not in the browser.

### Smaller gaps

| | Notes |
|---|---|
| An example Grafana dashboard | Better made after somebody has used the metrics |
| Tests of a running server that know nothing of its insides | The specification asks for a separate suite. What exists is `client/test.sh`, which drives the real program with `curl` but covers only the main paths, and tests of the whole API inside one process |
| Tests that run by themselves on every push | They are run by hand now. That works for as long as one of us remembers |
| Packages, a systemd unit, and signatures | There is only `go build` |
| Releases with numbers | A build is named after its commit. Go uses a tag such as `v0.1.0` instead, as soon as there is one |

## Possible, and not promised

Nothing here has been decided. The design leaves room for each. **Each needs somebody who wants it.**

| Idea | What would make it worth doing |
|---|---|
| Streaming uploads, such as `pg_dump \| curl` | Files that nobody has room to store before sending |
| Requests signed with a secret | Clients that cannot use HTTPS, on a network that cannot be trusted. Designed in [SIGNING.md](SIGNING.md) |
| Signing in through OIDC or LDAP | People leave, and their accounts stay |
| Changing settings through the API | Somebody runs many servers |
| More than one proxy on the way | Somebody has two |
| PostgreSQL instead of SQLite, or S3 instead of a disk | One server is too small, or must not be a single point of failure |
| Python and Node clients | Somebody writes the same wrapper twice |
| The IETF's resumable uploads | It is finished, and `curl` can do it |
| SFTP | Clients that cannot use HTTP at all |
| **A subscription as a directory** of hard links, where deleting a file means that it is no longer needed, and moving it means taking it from a queue | Programs on the same machine, or on one that mounts its disk, that should not have to know about Panama |

**Decided against:** WebDAV, encrypting files for people, giving a queue's work back by itself when a
worker is silent, and doing anything that contacts the Internet without being asked.

## Known weaknesses

**Never tested:** an old `curl` or an old operating system, real IPv6, Firefox, Safari itself, loss of
power, sustained load of any kind, files over 5 GB, and the server on anything but Linux.
[Stage 3 of the plan](ACCEPTANCE.md#stage-3-your-environment) is for these. Nor has anybody checked the
libraries for known vulnerabilities (`govulncheck ./...`), because it could not be reached from where
Panama is developed.

**By design:** one server, with nothing to take over if it fails.

## Waiting for a decision

1. **The licence.** Without one, nobody else may use Panama. It has to be settled before anything is
   published.
2. **URLs, names and fingerprints.** [Stage 1 of the plan](ACCEPTANCE.md#stage-1-on-paper). They are
   cheap to change today, and will not be after the first real client.
3. The [tentative decisions](SPEC.md#12-tentative-decisions), each with what would show it to be wrong.
