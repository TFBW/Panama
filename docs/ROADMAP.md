# Roadmap

**As of 2026-12-26.** What exists, what has been designed but not built, and what is only an idea.
The [specification](SPEC.md) says how each thing works; this says whether it is there.

| | |
|---|---|
| **Built** | Stages 1 to 4 |
| **Next** | Acceptance testing, by the [plan](ACCEPTANCE.md) |
| **Then** | Whatever that shows to be wrong, and after it, stage 5: outsiders and the public |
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

**The design of both stages is from 2026-12-26, and has not been reviewed.** Addresses and fields are in the
[API description](../api/openapi.yaml), marked `x-panama-planned`.

### Stage 5: outsiders and the public

| | What | Specification |
|---|---|---|
| **5.1** | **Private groups,** which do not exist for others. **Groups for outsiders,** whose accounts see only what was opened to them. **The viewer role,** which sees everything in one group, or on the server | 9.2 |
| **5.2** | **Group administrators,** who can only make and look after the accounts of one group. An organisation's own sign-up page can be one. There is none in Panama | 9.2 |
| **5.3** | **Channels that can be read without a subscription,** by accounts of chosen groups. Who does so is on record | 5.3, 6.3 |
| | **A port for outsiders,** so that the management port never faces the Internet | 9.3 |
| **5.4** | **A public directory** of hard links, which something such as nginx gives to anybody. Files past their deadline are emptied if something else still links to them | 9.7 |

This replaces an earlier design, in which Panama itself served files to strangers.

**Before 5.2 is used with real people from outside,** there has to be a way to erase somebody's personal details
([still open](SPEC.md#122-still-open)).

### Stage 6: the agent

A separate program that acts when something is published, and then confirms the file. It is set up in a file on its
own machine.

| | What | Specification |
|---|---|---|
| **6.1** | **Run a program,** such as one that sends email, or **call an address** | 9.8 |
| **6.2** | **Forward** files to another Panama. Run on the other machine, it pulls them | 9.8 |
| **6.3** | **Mirror** a public directory to another machine, or to nginx. Act on other events, such as a subscription that is late | 9.8 |

6.1 does not depend on stage 5, and could come before it.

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
| Channels that keep only so many of their newest files | Somebody publishes versions of one thing, and only the last few matter |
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
