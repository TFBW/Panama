package sqlite

// migrations bring a database up to date. Each is applied once, in order, in a
// transaction. Never change one that has been released: add another.
//
// Until Panama has real users the first one may still change. Raise baseline
// each time, so that a database made by an earlier prototype is refused instead
// of misunderstood.
//
// A database made since then can be updated, so if all that changes is something
// new, add a migration in any case. That spares people from starting again.
//
// Times are in milliseconds since 1970, UTC.
const baseline = 11

var migrations = []string{`
CREATE TABLE groups (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL UNIQUE,
	title      TEXT NOT NULL,
	team       TEXT NOT NULL,
	contact    TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	created_by TEXT NOT NULL,
	version    INTEGER NOT NULL DEFAULT 1
) STRICT;

CREATE TABLE accounts (
	id         INTEGER PRIMARY KEY,
	group_id   INTEGER NOT NULL REFERENCES groups,
	name       TEXT NOT NULL,
	title      TEXT NOT NULL,
	kind       TEXT NOT NULL CHECK (kind IN ('person', 'system')),
	team       TEXT NOT NULL,
	contact    TEXT NOT NULL,
	staging_quota INTEGER,
	disabled      INTEGER NOT NULL,
	administrator INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	created_by TEXT NOT NULL,
	version    INTEGER NOT NULL DEFAULT 1,
	seen_at    INTEGER,
	UNIQUE (group_id, name)
) STRICT;

-- A credential is a secret, a particular certificate, or whatever a CA issues to
-- a subject or DNS name.
CREATE TABLE credentials (
	id          TEXT NOT NULL PRIMARY KEY,
	account_id  INTEGER NOT NULL REFERENCES accounts,
	title       TEXT NOT NULL,
	hash        BLOB,
	certificate BLOB,
	key_hash    BLOB,
	ca          TEXT,
	subject     TEXT,
	dns_name    TEXT,
	expires_at  INTEGER, -- of the certificate most recently presented
	expires_as_of INTEGER, -- when that was recorded
	created_at  INTEGER NOT NULL,
	created_by  TEXT NOT NULL,
	used_at     INTEGER,
	CHECK ((hash IS NOT NULL) + (certificate IS NOT NULL) + (subject IS NOT NULL) + (dns_name IS NOT NULL) = 1),
	CHECK ((certificate IS NULL) = (key_hash IS NULL)),
	CHECK ((ca IS NOT NULL) = (subject IS NOT NULL OR dns_name IS NOT NULL))
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX credentials_by_secret ON credentials (account_id, hash) WHERE hash IS NOT NULL;
CREATE UNIQUE INDEX credentials_by_key ON credentials (key_hash) WHERE key_hash IS NOT NULL;
CREATE UNIQUE INDEX credentials_by_subject ON credentials (ca, subject) WHERE subject IS NOT NULL;
CREATE UNIQUE INDEX credentials_by_dns_name ON credentials (ca, dns_name) WHERE dns_name IS NOT NULL;
CREATE INDEX credentials_by_account ON credentials (account_id);

-- Only for people.
CREATE TABLE passwords (
	account_id INTEGER NOT NULL PRIMARY KEY REFERENCES accounts,
	hash       TEXT NOT NULL,
	temporary  INTEGER NOT NULL,
	expires_at INTEGER,
	changed_at INTEGER NOT NULL,
	changed_by TEXT NOT NULL,
	CHECK (temporary = (expires_at IS NOT NULL))
) STRICT;

-- Of those who are signed in with a browser.
CREATE TABLE sessions (
	hash       BLOB NOT NULL PRIMARY KEY,
	account_id INTEGER NOT NULL REFERENCES accounts,
	started_at INTEGER NOT NULL,
	used_at    INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
CREATE INDEX sessions_by_account ON sessions (account_id);

CREATE TABLE channels (
	id         INTEGER PRIMARY KEY,
	group_id   INTEGER NOT NULL REFERENCES groups,
	name       TEXT NOT NULL,
	title      TEXT NOT NULL,
	purpose    TEXT NOT NULL,
	team       TEXT NOT NULL,
	contact    TEXT NOT NULL,
	content    TEXT NOT NULL,
	min_days         INTEGER NOT NULL,
	max_days         INTEGER,
	alert_after_days REAL,
	stage      TEXT NOT NULL CHECK (stage IN ('active', 'deprecated', 'closed', 'archived')),
	notice     TEXT NOT NULL,
	withdrawals INTEGER NOT NULL DEFAULT 0, -- ever
	published   INTEGER NOT NULL DEFAULT 0, -- ever
	name_pattern   TEXT NOT NULL,
	name_template  TEXT NOT NULL,
	names_unique   INTEGER NOT NULL,
	name_time_zone TEXT NOT NULL,
	open           INTEGER NOT NULL,
	max_file_bytes INTEGER,
	created_at INTEGER NOT NULL,
	created_by TEXT NOT NULL,
	version    INTEGER NOT NULL DEFAULT 1,
	UNIQUE (group_id, name)
) STRICT;

CREATE TABLE publishers (
	id         INTEGER PRIMARY KEY,
	channel_id INTEGER NOT NULL REFERENCES channels,
	name       TEXT NOT NULL,
	title      TEXT NOT NULL,
	purpose    TEXT NOT NULL,
	team       TEXT NOT NULL,
	contact    TEXT NOT NULL,
	expected_gap_hours REAL,
	last_published_at  INTEGER,
	messages   INTEGER NOT NULL DEFAULT 0, -- ever published
	bytes      INTEGER NOT NULL DEFAULT 0,
	ended_at   INTEGER,
	announced_overdue INTEGER NOT NULL DEFAULT 0, -- what the event feed last said
	created_at INTEGER NOT NULL,
	created_by TEXT NOT NULL,
	version    INTEGER NOT NULL DEFAULT 1,
	UNIQUE (channel_id, name)
) STRICT;

CREATE TABLE publisher_accounts (
	publisher_id INTEGER NOT NULL REFERENCES publishers,
	account_id   INTEGER NOT NULL REFERENCES accounts,
	PRIMARY KEY (publisher_id, account_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX publisher_accounts_by_account ON publisher_accounts (account_id);

CREATE TABLE subscriptions (
	id         INTEGER PRIMARY KEY,
	channel_id INTEGER NOT NULL REFERENCES channels,
	name       TEXT NOT NULL,
	title      TEXT NOT NULL,
	purpose    TEXT NOT NULL,
	team       TEXT NOT NULL,
	contact    TEXT NOT NULL,
	depends    TEXT NOT NULL,
	queue      INTEGER NOT NULL,
	review_by  INTEGER,
	silenced_until  INTEGER,
	seen_at         INTEGER, -- these are when each last happened
	fetched_at      INTEGER,
	acknowledged_at INTEGER,
	missed_at       INTEGER,
	acknowledgements INTEGER NOT NULL DEFAULT 0,
	misses           INTEGER NOT NULL DEFAULT 0,
	ended_at         INTEGER,
	announced_health TEXT NOT NULL DEFAULT '', -- what the event feed last said
	announced_review INTEGER,
	created_at INTEGER NOT NULL,
	created_by TEXT NOT NULL,
	version    INTEGER NOT NULL DEFAULT 1,
	UNIQUE (channel_id, name)
) STRICT;

CREATE TABLE subscription_accounts (
	subscription_id INTEGER NOT NULL REFERENCES subscriptions,
	account_id      INTEGER NOT NULL REFERENCES accounts,
	PRIMARY KEY (subscription_id, account_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX subscription_accounts_by_account ON subscription_accounts (account_id);

-- The content that is held. A row is deleted before the file it names is, so
-- every row has a file.
CREATE TABLE blobs (
	fingerprint TEXT NOT NULL PRIMARY KEY,
	key         TEXT NOT NULL UNIQUE,
	length      INTEGER NOT NULL,
	checked_at  INTEGER NOT NULL, -- when its content was last known to be right
	damaged_at  INTEGER
) STRICT, WITHOUT ROWID;
CREATE INDEX blobs_by_check ON blobs (checked_at);

-- An unpublished row keeps its content from being deleted. A published one
-- does not: it is only there so that a repeated request can be recognised.
CREATE TABLE staging (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	account_id   INTEGER NOT NULL REFERENCES accounts,
	fingerprint  TEXT NOT NULL,
	name         TEXT NOT NULL,
	uploaded     INTEGER NOT NULL, -- 0 if the account only quoted the fingerprint
	updated_at   INTEGER NOT NULL,
	expires_at   INTEGER NOT NULL,
	published    INTEGER NOT NULL DEFAULT 0,
	UNIQUE (account_id, fingerprint)
) STRICT;
CREATE INDEX staging_by_fingerprint ON staging (fingerprint);
CREATE INDEX staging_by_expiry ON staging (expires_at);

-- A message outlives its content, so fingerprint does not refer to blobs.
CREATE TABLE messages (
	seq          INTEGER PRIMARY KEY AUTOINCREMENT,
	id           TEXT NOT NULL UNIQUE,
	channel_id   INTEGER NOT NULL REFERENCES channels,
	publisher_id INTEGER NOT NULL REFERENCES publishers,
	account_id   INTEGER NOT NULL REFERENCES accounts,
	staging_id   INTEGER REFERENCES staging ON DELETE SET NULL,
	fingerprint  TEXT NOT NULL,
	length       INTEGER NOT NULL,
	name         TEXT NOT NULL,
	description  TEXT NOT NULL,
	uploaded     INTEGER NOT NULL, -- as in staging
	published_at INTEGER NOT NULL,
	needs_content INTEGER NOT NULL DEFAULT 1, -- 0 once its content was given up
	owed         INTEGER NOT NULL DEFAULT 0, -- deliveries that are not settled; triggers keep it right
	withdrawn_at INTEGER,
	withdrawn_by TEXT,
	withdrawn_why TEXT
) STRICT;
CREATE INDEX messages_by_fingerprint ON messages (fingerprint);
CREATE INDEX messages_by_staging ON messages (staging_id) WHERE staging_id IS NOT NULL;
CREATE INDEX messages_by_name ON messages (channel_id, name);
CREATE INDEX messages_by_channel ON messages (channel_id, seq);
CREATE INDEX messages_by_time ON messages (published_at);
CREATE INDEX messages_with_content ON messages (seq) WHERE needs_content = 1;
CREATE INDEX messages_to_shred ON messages (channel_id, published_at) WHERE needs_content = 1;
CREATE INDEX messages_done ON messages (channel_id, published_at) WHERE needs_content = 1 AND owed = 0;
CREATE INDEX messages_owed ON messages (channel_id, published_at) WHERE needs_content = 1 AND owed > 0;

CREATE TABLE deliveries (
	subscription_id INTEGER NOT NULL REFERENCES subscriptions,
	message_seq     INTEGER NOT NULL REFERENCES messages,
	state           TEXT NOT NULL DEFAULT 'pending'
	                CHECK (state IN ('pending', 'claimed', 'acknowledged', 'missed', 'cancelled')),
	settled_at      INTEGER,
	first_fetched   INTEGER,
	last_fetched    INTEGER,
	requeued_at     INTEGER,
	PRIMARY KEY (subscription_id, message_seq),
	CHECK ((state IN ('pending', 'claimed')) = (settled_at IS NULL))
) STRICT, WITHOUT ROWID;
CREATE INDEX deliveries_pending ON deliveries (subscription_id, message_seq) WHERE state = 'pending';
CREATE INDEX deliveries_owed ON deliveries (subscription_id, message_seq) WHERE settled_at IS NULL;
CREATE INDEX deliveries_by_message ON deliveries (message_seq);

-- Making room starts with what nobody is owed, and must not have to search
-- through a great many messages for that. A delivery is only ever deleted with its
-- message.
CREATE TRIGGER deliveries_added AFTER INSERT ON deliveries WHEN new.settled_at IS NULL
	BEGIN UPDATE messages SET owed = owed + 1 WHERE seq = new.message_seq; END;
CREATE TRIGGER deliveries_settled AFTER UPDATE OF settled_at ON deliveries WHEN old.settled_at IS NULL AND new.settled_at IS NOT NULL
	BEGIN UPDATE messages SET owed = owed - 1 WHERE seq = new.message_seq; END;
CREATE TRIGGER deliveries_revived AFTER UPDATE OF settled_at ON deliveries WHEN old.settled_at IS NOT NULL AND new.settled_at IS NULL
	BEGIN UPDATE messages SET owed = owed + 1 WHERE seq = new.message_seq; END;

-- Claims, past and present. One that has not ended is an item in the account's
-- work area, and its delivery is in the state "claimed".
CREATE TABLE work (
	seq             INTEGER PRIMARY KEY AUTOINCREMENT,
	id              TEXT NOT NULL UNIQUE,
	subscription_id INTEGER NOT NULL,
	message_seq     INTEGER NOT NULL,
	account_id      INTEGER NOT NULL REFERENCES accounts,
	worker          TEXT NOT NULL,
	claimed_at      INTEGER NOT NULL,
	ended_at        INTEGER,
	outcome         TEXT CHECK (outcome IN ('finished', 'requeued', 'missed', 'cancelled')),
	FOREIGN KEY (subscription_id, message_seq) REFERENCES deliveries,
	CHECK ((ended_at IS NULL) = (outcome IS NULL))
) STRICT;
CREATE INDEX work_by_message ON work (subscription_id, message_seq);
CREATE UNIQUE INDEX work_current ON work (subscription_id, message_seq) WHERE ended_at IS NULL;
CREATE INDEX work_by_account ON work (account_id, seq) WHERE ended_at IS NULL;

-- What people have written about records, and what Panama has. One of publisher_id
-- and subscription_id may be set; if neither is, it is about the channel.
CREATE TABLE notes (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	channel_id      INTEGER NOT NULL REFERENCES channels,
	publisher_id    INTEGER REFERENCES publishers,
	subscription_id INTEGER REFERENCES subscriptions,
	written_at      INTEGER NOT NULL,
	author          TEXT NOT NULL,
	text            TEXT NOT NULL,
	CHECK (publisher_id IS NULL OR subscription_id IS NULL)
) STRICT;
-- What is known about the time, in a single row.
CREATE TABLE clock (
	id          INTEGER PRIMARY KEY CHECK (id = 1),
	trusted_at  INTEGER NOT NULL,
	detected_at INTEGER,
	waited      INTEGER NOT NULL
) STRICT;

CREATE TABLE grants (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	id         TEXT NOT NULL UNIQUE,
	account_id INTEGER NOT NULL REFERENCES accounts,
	group_id   INTEGER NOT NULL REFERENCES groups,
	role       TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	created_by TEXT NOT NULL,
	UNIQUE (account_id, group_id, role)
) STRICT;
CREATE INDEX grants_by_group ON grants (group_id);

-- What happened. Names are kept as they were, so that nothing can change it.
CREATE TABLE events (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	at         INTEGER NOT NULL,
	type       TEXT NOT NULL,
	group_name TEXT, -- NULL if it is about the server
	subject    TEXT NOT NULL,
	actor      TEXT NOT NULL,
	audited    INTEGER NOT NULL,
	data       TEXT NOT NULL -- JSON
) STRICT;
CREATE INDEX events_by_group ON events (group_name, seq);
CREATE INDEX events_audited ON events (group_name, seq) WHERE audited = 1;
CREATE INDEX events_by_time ON events (at);

CREATE INDEX notes_by_subject ON notes (channel_id, publisher_id, subscription_id, id);
`, `
ALTER TABLE accounts ADD COLUMN believed_from TEXT NOT NULL DEFAULT '[]'; -- JSON
`, `
ALTER TABLE subscriptions ADD COLUMN backlog INTEGER NOT NULL DEFAULT 0; -- whether it began with what was there already
`, `
ALTER TABLE subscriptions ADD COLUMN courtesy INTEGER NOT NULL DEFAULT 0; -- it has no deliveries, and shows what is there
CREATE INDEX messages_there ON messages (channel_id, seq) WHERE needs_content = 1;
`}
