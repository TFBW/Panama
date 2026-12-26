# Panama architecture

**Status:** adopted tentatively, 2026-12-23. Read with `docs/SPEC.md`, which defines behaviour. This document defines structure.

**[Agreed]** marks what the senior engineer decided directly. Everything else is tentative: adopted for now, subject to experience.

## 1. Principles

- The system is modelled as components. Each has a basic default and the potential to be replaced. **[Agreed]**
- The UI is an integrated but conceptually independent web app that works only through the management API. **[Agreed]**
- **One core holds all the rules.** Modules supply storage, identity and access. They never decide what a delivery state means or when a file expires.
- **Modules depend on the core, never on each other.**
- **Nothing authoritative lives only in memory.** Sessions, locks and who has claimed what belong in the catalogue. This costs little now, and is what would make several server nodes possible later.

## 2. Structure

```
  Producers and consumers         Browser        Scripts, panama apply
            |                        |                     |
            |                     [ UI ]                   |
            |                        |                     |
   [ Transfer interface ]        [      Management API       ]
            |                                  |
            +---------------+------------------+
                            |
                    [ Authentication ]
                            |
                        [ CORE ]----- metrics, event feed
                            |
              +-------------+-------------+
              |                           |
        [ Catalogue ]             [ Content store ]
```

## 3. Modules

| Module | Responsibility | Default | Likely alternatives |
|---|---|---|---|
| **Catalogue** | Records of channels, publishers, subscriptions, messages, deliveries, accounts, roles, staging and work areas, notes and audit log | SQLite | PostgreSQL |
| **Content store** | File content, including partial uploads. Shared by all tenants and deduplicated across them | Local filesystem | S3-compatible storage |
| **Authentication** | Establishes which account is calling | Basic, client certificates, stated, and browser sessions with local passwords | OIDC, LDAP, signed requests (`docs/SIGNING.md`) |
| **Transfer interface** | How files get in and out | HTTP | SFTP, or anything else worth adapting |
| **UI** | Human administration | Built-in web app | Any other app using the API |

Authentication is the one module where several implementations run at once, chosen per port. It says only *who* is calling. What they may do is decided by the core, so roles mean the same thing however someone signed in.

### 3.1 Not modules

| Part | Why it is fixed |
|---|---|
| **Core rules** | If these varied, two Panama servers would not mean the same thing by "acknowledged" |
| **Management API** | It is the contract that makes the UI replaceable |
| **Metrics** | OpenMetrics is already the interface that lets other tools be swapped. They are worked out from the records at each request, not kept beside them, so the two cannot disagree |

### 3.2 Notifications and other actions

Email, chat, ticketing, scripts and calls to other systems are not modules, and the server does none of them. The management API offers an **event feed** of everything that happens, readable from any point in the past. A separate program can follow it and send whatever an organisation wants, in any language, without being able to slow or crash the server.

For what should happen when a file is published, there will be **the agent** (9.8 of the specification, stage 6). It is the same binary, but a client like any other, run by whoever needs the action. So the server never runs a script, never calls an address that somebody gave it, and holds no secret that is of use anywhere else. The agent gets no operation of its own in the API. If it seems to need one, other clients do too.

## 4. Catalogue

**Configuration and delivery state share one store.** They look separable, but publishing must read the active subscriptions and create a delivery for each in one transaction. With two stores, a subscription added or ended at the wrong moment could silently lose files.

**The interface is a set of domain operations, not general database access.** For example:

- publish a staged upload to a set of channels, creating every message and delivery
- claim the oldest message in a queue
- acknowledge a delivery
- withdraw a message, cancelling whatever is still owed
- give up enough content to free some space, noting who missed what

Each is atomic. An implementation may achieve that however its database does it best. A generic "read and write rows" interface would push locking differences between databases up into the core.

**Why SQLite.** Configuration is tiny, but deliveries are not: 1,000 files a day with five subscribers each makes about 215 MB of records in 400 days, against under 1 MB of configuration. That ledger needs changes that are all or nothing, survival of crashes, and answers to awkward questions such as "who is late?" Plain files cannot do the first. A key-value store such as bbolt can do the first two, but every index and query would have to be written by hand. SQLite does all three in one file that ordinary tools can open years later.

**The driver** is `ncruces/go-sqlite3`: SQLite itself translated into Go, so no C compiler is needed and Panama can be built for any supported system from any other. The cost is that its file access and locking are a new implementation, less proven than the original. It passes the same tests as the C driver (`mattn/go-sqlite3`), and flushes to disk at the same points. Both use the same file format and only one package uses the driver, so going back would need no conversion of data.

**Before anyone relies on Panama,** it must be tested by cutting the power to a virtual machine while it is writing. Killing the process, as the present tests do, cannot show that data survives a power failure.

PostgreSQL is the only alternative planned. MySQL, mentioned in 2024, is dropped: every additional database multiplies testing, and nobody has asked for it.

### 4.1 Extending across a protocol

Where something outside needs to plug in, a common external protocol is preferred to code inside the server. **[Agreed in principle]** The transfer interface, management API, event feed, OpenMetrics and OIDC all follow this. PostgreSQL and S3 are the same idea on the storage side.

## 5. Content store

Operations: write to an upload from a given offset, open, delete, list by age, report free space, list an owner's unfinished uploads, and discard stale ones. Completing an upload is part of writing its last byte: the store checks the hash and makes the file permanent before saying so.

**Every stored copy has its own key:** the fingerprint, then a random part. If files were stored under the fingerprint alone, deleting unwanted content could destroy a new copy of the same content, uploaded at that moment. With separate keys that cannot happen, and no locks are needed.

**Keeping content and catalogue in step.** No transaction covers both, so the order matters:

- Content is stored before the catalogue is told of it.
- Content is deleted after the catalogue has forgotten it.

The catalogue therefore never refers to content that does not exist, unless it is marked as damaged or missing. Restoring a dump is what makes such marks: records can come back without their files. A crash between the steps leaves a file that nothing refers to, which a regular tidy-up removes once it is a day old.

The filesystem store locks its directory, so that two servers cannot use it at once.

**Public files are hard links** (9.7 of the specification, stage 5). Making them is an ability that a store may have or not, and not part of the interface that every store must have. The filesystem store has it. The catalogue still decides what is there: the link count is only used to find out whether deleting a file really freed it.

Managing every subscription in this way was considered: a private directory of links for each, where deleting a file means that it is no longer needed. **It was not chosen for the records themselves.** A directory shows who still has a file, but not whether it was collected, expired or lost, nor when it arrived, and all links to a file share one set of times. Putting a file in many directories cannot be done all or nothing, and each needs its own write to the disk. Directories may still come as another way to *use* a subscription, on top of the catalogue.

S3-compatible storage differs in ways the interface must allow for:

- It has no links, so with it a public directory would have to be a copy, made by the agent.

- It cannot append freely; it assembles parts with a minimum size. Resumable uploads need care.
- "Free space" may have no meaning. Reclaiming (4.6 of the specification) would need a quota instead.
- Handing clients direct links to storage would bypass Panama, so fetches could not be tracked. Content must flow through the server.

## 6. The UI as an independent app

- It is static files that run in the browser and call the management API. The server renders no pages.
- It is built into the binary by default. It can be disabled, or replaced by another set of files.
- It is plain JavaScript modules, with no framework, build step or anything downloaded. What runs is what is in `internal/ui/assets`, and can be read there.
- Text from records only ever goes into a page as text. A strict content security policy is a second line of defence.
- **The help is made in the browser,** from the Markdown in `docs/guide` and from the description of the API, which the server hands out as they are (`internal/library`). `markdown.js` knows as much Markdown as the guide uses, and makes elements rather than HTML. A test looks for anything in the pages that it did not understand.
- Only `hash.js` runs apart from the pages, in a worker, so that checking a large file does not hold them up.
- `test/browser.py` tests it with a real server and Chrome. `test/webdriver.py` is a shorter test for whichever browser is installed: Firefox, WebKit or Safari. `test/guide.py` runs the commands in the guide.
- The API is described in an OpenAPI document, `api/openapi.yaml`, **written before the code** and checked against the code: every reply that a test receives must agree with it.
- `panama apply` uses the same API. Two different clients from the start keep the API honest.

Consequences for the API:

- **Judgements are made by the server.** Health, impact and the follow-up draft come from the API, so every UI gives the same answer.
- **Simultaneous edits are detected.** An update based on an out-of-date copy is refused, not silently applied over someone else's.
- **Errors name the field at fault,** so a form can show them in place.
- **Lists come in pages.**

Two exceptions are unavoidable:

- **Signing in:** a browser uses a session cookie, where programs prove their identity on every request.
- **The first administrator:** nobody can sign in to create them, so `panama init` does it directly on the server.

### 6.1 Routing

Names can never collide with `~` or `-`, but Go's standard router does not know that. It rejects `/v1/~/staging/{fingerprint}` beside `/v1/{group}/{channel}/messages` as ambiguous. The server must therefore first split requests by whether the leading segments are `~`, `-` or a name, with a separate route table for each. Tested against every route in the API description: several conflicts without the split, none with it.

## 7. How modules are built

Modules are compiled into the one binary and selected by configuration. They are not loaded at run time (the senior engineer has no fundamental objection for now): Go's support for that is fragile, and it would sacrifice the single-binary deployment.

**An interface with one implementation is a guess.** To keep that in check:

- The catalogue and content store each have a second, in-memory implementation used for testing.
- Each has a shared test suite that every implementation must pass, including crash and concurrency tests.
- The alternatives above are named to shape the interfaces. None is promised for version 1.
- New boundaries are added when a real second implementation is wanted, not before.
