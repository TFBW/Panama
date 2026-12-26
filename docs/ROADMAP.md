# Roadmap

**As of 2026-12-26.** What exists, what has been designed but not built, and what is only an idea.
The [specification](SPEC.md) says how each thing works; this says whether it is there.

| | |
|---|---|
| **Built** | Stages 1 to 4 |
| **Next** | Acceptance testing, by the [plan](ACCEPTANCE.md) |
| **Then** | Whatever that shows to be wrong, and after it, stage 5: public access |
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
| | Late, missing and overdue are noticed. Following up, and impact before turning something off | 5 |
| | Guaranteed and maximum retention. Making room when the disk fills | 4.6 |
| | Withdrawing messages, ending relations, and closing channels in steps | 4.4, 5.4, 5.5 |
| | Roles, audit log, event feed, metrics, example alert rules | 9.1, 9.2, 10 |
| | Integrity scan, and suspicion of clocks that jump | 4.5, 4.7 |
| | Dump, restore, and moving a channel to another server | 9.5 |
| | Naming policies, limits on size, channels that anyone may join | 2.3, 9.2 |
| **3. Browser** | All of the above but moving, copying and changing settings. Uploads that resume by themselves | 9.1 |
| **4. Stated identity** | Clients believed by their address, or by their address and one proxy | 7.1 |

`curl` is enough for all transfers. `client/panama.sh` makes that shorter.

## Designed, but not built

### Stage 5: public access

The riskiest stage, because anybody at all can reach it. The addresses and fields are in the
[API description](../api/openapi.yaml), marked `x-panama-planned`.

| | What | Specification |
|---|---|---|
| **5.1** | **Private groups.** To outsiders, they and all in them do not exist | 9.2 |
| **5.2** | **The viewer role:** see everything in one group, or on the server, and add notes. Pointless until groups can be private | 9.2 |
| **5.3** | **Public channels:** a list, a file, and "the latest file of this name", without an account | 6.3 |
| **5.4** | Public channels that keep only so many of their newest messages | 4.6 |
| **5.5** | Counts of public requests, in the metrics and in a channel's impact | 5.3, 10 |
| **5.6** | **Limits on abuse,** by address. Today only signing in with a password has a limit | 6.3 |

5.1 and 5.2 are also useful without the rest, wherever tenants should not see each other. The design of
5.6 is thin: the specification says only that there is a limit. It needs a proper look first.

### Smaller gaps

| | Notes |
|---|---|
| An example Grafana dashboard | Better made after somebody has used the metrics |
| Tests of a running server that know nothing of its insides | The specification asks for a separate suite. What exists is `client/test.sh`, which drives the real program with `curl` but covers only the main paths, and tests of the whole API inside one process |
| Tests that run by themselves on every push | They are run by hand now. That works for as long as one of us remembers |
| Packages, a systemd unit, and signed releases | There is only `go build` |
| A version number | Neither the program nor its API can say which version it is |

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
| Sending notifications itself | Not planned: another program can follow the event feed and send them |

**Decided against:** WebDAV, encrypting files for people, giving a queue's work back by itself when a
worker is silent, and doing anything that contacts the Internet without being asked.

## Known weaknesses

**Never tested:** an old `curl` or an old operating system, real IPv6, Firefox, Safari itself, loss of
power, sustained load of any kind, files over 5 GB, and the server on anything but Linux.
[Stage 3 of the plan](ACCEPTANCE.md#stage-3-your-environment) is for these. Nor has anybody checked the
libraries for known vulnerabilities (`govulncheck ./...`), because it could not be reached from where
Panama is developed.

**By design:** one server, with nothing to take over if it fails.

**Found while writing the acceptance plan,** and not fixed yet:

- `curl --json` works for creating things but not for changing them, because a `PATCH` insists on
  `Content-Type: application/merge-patch+json`. Accepting plain JSON as well would do no harm.
- `panama apply` lists everything that the file does not mention, so a file that changes one thing
  prints a dozen lines about others.

## Waiting for a decision

1. **The licence.** Without one, nobody else may use Panama. It has to be settled before anything is
   published.
2. **URLs, names and fingerprints.** [Stage 1 of the plan](ACCEPTANCE.md#stage-1-on-paper). They are
   cheap to change today, and will not be after the first real client.
3. The [tentative decisions](SPEC.md#12-tentative-decisions), each with what would show it to be wrong.
