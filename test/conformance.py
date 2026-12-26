#!/usr/bin/env python3
"""Compares a running server with docs/SPEC.md and api/openapi.yaml, over HTTP only.

    python3 test/conformance.py                      builds Panama, and tests a new server
    python3 test/conformance.py --transfer http://HOST:8480 --management http://HOST:8481 \\
        --admin admin.curlrc                         tests one that is running already

It was written from those two documents, without looking at the code, and should stay
that way: if it disagrees with the server, one of the three is wrong, and it is worth
finding out which. It knows nothing of how the server works, so that it would do as well
for one that somebody else wrote.

NEVER run it against a server that matters. It makes groups, accounts and channels, whose
names are permanent. They have a random part, so that it can be repeated.

It goes on after a difference, and lists them all at the end. Before each is the section of
the specification that it is about. It needs only Python; if openssl is there, it tests
certificates as well.
"""
import argparse
import base64
import collections
import concurrent.futures
import contextlib
import datetime
import hashlib
import http.client
import json
import pathlib
import re
import secrets
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import time
import traceback
import urllib.parse

ROOT = pathlib.Path(__file__).resolve().parent.parent
RUN = secrets.token_hex(3)
NAME = re.compile(r"[A-Za-z0-9_][A-Za-z0-9._~-]{0,199}")


def fingerprint(data):
    return f"sha256-{hashlib.sha256(data).hexdigest()}-{len(data)}"


def fresh(size=100):
    return secrets.token_bytes(size)


def when(text):
    return datetime.datetime.fromisoformat(text.replace("Z", "+00:00"))


class Report:
    """What was compared, and what differs."""

    def __init__(self):
        self.checks, self.differences = 0, []

    def check(self, section, what, holds, got=None):
        self.checks += 1
        if not holds:
            shown = "" if got is None else f"\n      got: {str(got)[:400]}"
            line = f"{section}: {what}{shown}"
            if line not in self.differences:
                self.differences.append(line)
                print("DIFFERS", line, flush=True)
        return holds


class Description:
    """api/openapi.yaml, as the server gives it out."""

    def __init__(self, doc, report):
        self.doc, self.report = doc, report
        self.seen = collections.defaultdict(set)  # statuses, by operation
        self.paths = [(p.split("/"), p) for p in doc["paths"]]

    def real(self, x):
        while "$ref" in x:
            target = self.doc
            for part in x["$ref"][2:].split("/"):
                target = target[part]
            x = target
        return x

    def operations(self):
        for path, ops in self.doc["paths"].items():
            for method, op in ops.items():
                if method != "parameters" and not op.get("x-panama-planned"):
                    yield method.upper(), path, op

    def find(self, path):
        parts, best = path.split("/"), None
        for template, name in self.paths:
            if len(template) != len(parts):
                continue
            score = 0
            for t, p in zip(template, parts):
                if t == p:
                    score += 2
                elif t.startswith("{") and p not in ("", "~", "-"):
                    score += 1
                else:
                    break
            else:
                if best is None or score > best[0]:
                    best = (score, name)
        return best and best[1]

    def compare(self, method, path, reply):
        name = self.find(path)
        op = name and self.doc["paths"][name].get(method.lower())
        if not op or op.get("x-panama-planned"):
            self.report.check("openapi", f"{method} {path} is not described, so it is a 404 or 405", reply.status in (404, 405), reply)
            return
        self.seen[method, name].add(reply.status)
        described = op["responses"].get(str(reply.status))
        if not self.report.check("openapi", f"{method} {name} describes every status", described is not None, reply):
            return
        described = self.real(described)
        kind = reply.kind()
        error = reply.status >= 400
        if reply.status == 204:
            self.report.check("openapi", f"{method} {name}: a 204 has nothing in it", not reply.body, reply)
        elif error and kind == "application/json":
            self.value(f"{method} {name}: an error", reply.json(), {"$ref": "#/components/schemas/Error"})
        elif error:
            self.report.check("openapi", f"{method} {name}: an error is text or JSON", kind == "text/plain", (kind, reply))
        elif self.report.check("openapi", f"{method} {name}: {reply.status} is of a type that is described", kind in described.get("content", {}), (kind, reply)):
            schema = described["content"][kind].get("schema")
            if kind == "application/json" and schema:
                self.value(f"{method} {name}: the reply", reply.json(), schema)
        for header in described.get("headers", {}):
            if header == "ETag":
                self.report.check("openapi", f"{method} {name}: {reply.status} has an ETag", header in reply.headers, dict(reply.headers))

    def value(self, where, v, schema):
        schema = self.real(schema)
        for part in schema.get("allOf", []):
            self.value(where, v, part)
        check = lambda what, holds: self.report.check("openapi", f"{where} {what}", holds, repr(v)[:200])
        types = schema.get("type")
        if types:
            types = types if isinstance(types, list) else [types]
            is_a = {"null": v is None, "boolean": isinstance(v, bool), "integer": isinstance(v, int) and not isinstance(v, bool), "string": isinstance(v, str),
                    "number": isinstance(v, (int, float)) and not isinstance(v, bool), "array": isinstance(v, list), "object": isinstance(v, dict)}
            if not check(f"is of type {' or '.join(types)}", any(is_a[t] for t in types)):
                return
        if v is None:
            return
        if "enum" in schema:
            check(f"is one of {schema['enum']}", v in schema["enum"])
        if isinstance(v, str):
            if "pattern" in schema:
                check(f"matches {schema['pattern']}", re.search(schema["pattern"], v))
            if schema.get("format") == "date-time":
                check("is a date and time in UTC", re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z", v))
            if schema.get("format") == "date":
                check("is a date", re.fullmatch(r"\d{4}-\d\d-\d\d", v))
        if isinstance(v, int) and "minimum" in schema:
            check(f"is at least {schema['minimum']}", v >= schema["minimum"])
        if isinstance(v, list) and "items" in schema:
            for x in v:
                self.value(f"{where}[]", x, schema["items"])
        if isinstance(v, dict) and "properties" in schema:
            for k in schema.get("required", []):
                check(f"has {k!r}", k in v)
            for k, x in v.items():
                known = schema["properties"].get(k)
                if check(f"has nothing that is not described: {k!r}", known is not None and not self.real(known).get("x-panama-planned") and not known.get("x-panama-planned")):
                    self.value(f"{where}.{k}", x, known)


class Reply:
    def __init__(self, status, headers, body):
        self.status, self.headers, self.body = status, headers, body

    def kind(self):
        return (self.headers.get("Content-Type") or "").split(";")[0].strip()

    @property
    def text(self):
        return self.body.decode("utf-8", "replace")

    def json(self):
        try:
            return json.loads(self.body)
        except ValueError:
            return {}

    def lines(self):
        return [line.split("\t") for line in self.text.splitlines()]

    def __repr__(self):
        return f"{self.status} {self.text[:300]!r}"


class Server:
    def __init__(self, transfer, management, admin, report, restart=None, trust=None):
        self.restart, self.trust = restart, trust
        self.ports = {"transfer": urllib.parse.urlsplit(transfer), "management": urllib.parse.urlsplit(management)}
        self.report, self.identity = report, {"admin": admin}
        self.description = None
        doc = self.call("GET", "/files/openapi.json", None)
        if doc.status != 200:
            sys.exit(f"the server does not give out /files/openapi.json: {doc}")
        self.description = Description(doc.json(), report)

    def connect(self, port, timeout=70, certificate=None):
        at = self.ports[port]
        if at.scheme == "http":
            return http.client.HTTPConnection(at.hostname, at.port, timeout=timeout)
        context = ssl.create_default_context(cafile=self.trust)
        if certificate:
            context.load_cert_chain(*certificate)
        return http.client.HTTPSConnection(at.hostname, at.port, timeout=timeout, context=context)

    def basic(self, who):
        return "Basic " + base64.b64encode(":".join(self.identity[who]).encode()).decode()

    def call(self, method, path, who="admin", body=None, port="management", described=True, certificate=None, **headers):
        """Makes a request. A body that is neither bytes nor text goes as JSON. In the
        names of headers, _ stands for -."""
        headers = {k.replace("_", "-"): v for k, v in headers.items()}
        if who:
            headers.setdefault("Authorization", self.basic(who))
        if body is not None and not isinstance(body, (bytes, str)):
            body = json.dumps(body)
            headers.setdefault("Content-Type", "application/json")
        c = self.connect(port, certificate=certificate)
        try:
            c.request(method, path, body.encode() if isinstance(body, str) else body, headers)
            r = c.getresponse()
            reply = Reply(r.status, r.headers, r.read())
        finally:
            c.close()
        if self.description and described:
            self.description.compare(method, path.split("?")[0], reply)
        return reply

    # What most tests need

    def make(self, path, record, who="admin"):
        r = self.call("POST", path, who, record)
        if r.status != 201:
            raise Refused(f"POST {path} {record}: {r}")
        return r.json()

    def account(self, name, kind="system", **more):
        group, short = name.split("/")
        self.make(f"/v1/{group}/-/accounts", {"name": short, "kind": kind, **more})
        self.identity[name] = (name, self.make(f"/v1/{group}/-/accounts/{short}/credentials", {"type": "secret", "title": "test"})["secret"])
        return name

    def channel(self, name, publishers=(), subscriptions=(), **more):
        group, short = name.split("/")
        self.make(f"/v1/{group}/-/channels", {"name": short, "purpose": "Testing", "team": "Testers", **more})
        for p in publishers:
            self.publisher(name, *p)
        for s in subscriptions:
            self.subscription(name, *s)
        return f"/v1/{name}"

    def publisher(self, channel, name, *accounts, **more):
        return self.make(f"/v1/{channel}/publishers", {"name": name, "purpose": "Testing", "team": "Testers", "accounts": accounts, **more})

    def subscription(self, channel, name, *accounts, **more):
        self.make(f"/v1/{channel}/subscriptions", {"name": name, "purpose": "Testing", "team": "Testers", "accounts": accounts, **more})
        return f"/v1/{channel}/subscriptions/{name}"

    def change(self, path, who="admin", **fields):
        return self.call("PATCH", path, who, fields, If_Match=self.call("GET", path).headers.get("ETag", ""))

    def stage(self, who, data, **headers):
        return self.call("PUT", f"/v1/~/staging/{fingerprint(data)}", who, data, port="transfer", **headers)

    def publish(self, who, data, *channels, name=None, body=None, **headers):
        """Stages and publishes, and returns the reply to the second."""
        self.stage(who, data)
        q = [("channel", c) for c in channels] + ([("name", name)] if name else [])
        return self.call("POST", f"/v1/~/staging/{fingerprint(data)}/publish?{urllib.parse.urlencode(q)}", who, body, port="transfer", **headers)

    def send(self, who, data, channel, name="file"):
        """Publishes, and returns the message ID."""
        r = self.publish(who, data, channel, name=name)
        if r.status != 201:
            raise Refused(f"publishing to {channel}: {r}")
        return r.lines()[0][1]

    def waiting(self, subscription, who, query=""):
        return self.call("GET", f"{subscription}/messages{query}", who, port="transfer")

    def ids(self, subscription, who, query=""):
        return [x[0] for x in self.waiting(subscription, who, query).lines()]

    def ack(self, subscription, who, message, data):
        return self.call("POST", f"{subscription}/messages/{message}/ack?fingerprint={fingerprint(data)}", who, port="transfer")

    def attention(self, **about):
        items = self.call("GET", "/v1/-/attention").json().get("items", [])
        return [i for i in items if all(i.get(k) == v for k, v in about.items())]


class Refused(Exception):
    """Something that a test only needed, and that is not what it is about."""


def until(holds, seconds):
    """Waits for something to come true."""
    end = time.monotonic() + seconds
    while not (got := holds()) and time.monotonic() < end:
        time.sleep(0.25)
    return got


TESTS = []


def test(f):
    TESTS.append(f)
    return f


class World:
    """The groups and accounts that the tests share. Each test makes channels of its own."""

    def __init__(self, s):
        self.s, self.count = s, 0
        self.a, self.b = f"t{RUN}a", f"t{RUN}b"
        for g in self.a, self.b:
            s.make("/v1/-/groups", {"name": g, "title": "For testing"})
        a = lambda n: s.account(f"{self.a}/{n}", team="Testers")
        self.maker, self.other_maker, self.eli, self.second, self.nobody, self.boss = a("maker"), a("maker2"), a("eli"), a("second"), a("nobody"), a("boss")
        self.stranger = s.account(f"{self.b}/stranger")
        s.make(f"/v1/{self.a}/-/roles", {"account": self.boss, "role": "channel_manager"})

    def name(self, what="c"):
        self.count += 1
        return f"{self.a}/{what}{self.count}"

    def flow(self, **more):
        """A channel with one publisher, and one subscription that is owed everything."""
        n = self.name()
        self.s.channel(n, [("source", self.maker)], [("sink", self.eli)], **more)
        return n, f"/v1/{n}/subscriptions/sink"


# Section 2: concepts

@test
def patterns(s, w, check):
    n, sink = w.flow()
    one, two, three = fresh(), fresh(), fresh()
    first = s.send(w.maker, one, n)
    late = s.subscription(n, "late", w.eli, w.second)
    whole = s.subscription(n, "whole", w.second, backlog=True)
    second = s.send(w.maker, two, n)
    check("2.1", "a subscription is owed everything published while it is active", s.ids(sink, w.eli) == [first, second], s.ids(sink, w.eli))
    check("5.1", "without a backlog, it is owed only what is published from then on", s.ids(late, w.eli) == [second], s.ids(late, w.eli))
    check("5.1", "with a backlog, it begins with what the channel still has, oldest first", s.ids(whole, w.second) == [first, second], s.ids(whole, w.second))
    s.ack(late, w.eli, second, two)
    check("2.1", "accounts that share a subscription share one view", s.ids(late, w.second) == [], s.ids(late, w.second))
    check("2.1", "other subscriptions still have what one has acknowledged", s.ids(sink, w.eli) == [first, second], s.ids(sink, w.eli))
    # Several publishers, one subscription.
    s.publisher(n, "source2", w.other_maker)
    third = s.send(w.other_maker, three, n)
    got = s.waiting(sink, w.eli).lines()
    check("2.1", "several publishers can feed one subscription", [x[3] for x in got] == ["source", "source", "source2"] and got[-1][0] == third, got)


@test
def names(s, w, check):
    make = lambda path, **r: s.call("POST", path, body={"purpose": "p", "team": "t", **r})
    longest = "x" * 200
    channels = f"/v1/{w.a}/-/channels"
    for good in "_a", "0a", "a.b_c~d-e", longest:
        r = make(channels, name=good)
        check("2.2", f"{good[:20]!r} is a name for a channel", r.status == 201, r)
        check("2.2", f"{good[:20]!r} can be used in an address", s.call("GET", f"/v1/{w.a}/{good}").status == 200)
    for bad in "-a", ".a", "~a", "", "a b", "a/b", "é", "a%20", longest + "x":
        r = make(channels, name=bad)
        check("2.2", f"{bad[:20]!r} is no name for a channel, and gets 422", r.status == 422, r)
        r = s.call("POST", "/v1/-/groups", body={"name": bad})
        check("2.2", f"{bad[:20]!r} is no name for a group, and gets 422", r.status == 422, r)
        r = s.call("POST", f"/v1/{w.a}/-/accounts", body={"name": bad, "kind": "system"})
        check("2.2", f"{bad[:20]!r} is no name for an account, and gets 422", r.status == 422, r)
    n, _ = w.flow()
    group, short = n.split("/")
    check("2.2", "a channel's name is unique in its group", make(channels, name=short).status == 409)
    s.make(f"/v1/{w.b}/-/channels", {"name": short, "purpose": "p", "team": "t"})
    check("2.2", "another group can have a channel of the same name", s.call("GET", f"/v1/{w.b}/{short}").status == 200)
    r = make(channels, name=short.upper())
    check("2.2", "names that differ in case are different names", r.status == 201, r)
    r = s.change(f"/v1/{n}", name="another")
    check("2.2", "a name cannot be changed", 400 <= r.status < 500 and s.call("GET", f"/v1/{n}").status == 200, r)
    r = s.change(f"/v1/{n}", title="Another title")
    check("2.2", "a title can be changed", r.status == 200 and r.json()["title"] == "Another title", r)
    data = fresh()
    for bad in "a b", "../a", "-a", longest + "x":
        r = s.publish(w.maker, data, n, name=bad)
        check("2.2", f"a file cannot be called {bad[:20]!r}", r.status in (400, 422), r)
    r = s.publish(w.maker, data, n, name=longest)
    check("2.2", "a file can have a name of 200 characters", r.status == 201 and r.lines()[0][2] == longest, r)
    r = s.publish(w.maker, data, n, name="again")
    check("2.2", "the same content can be in a channel several times, under different names", r.status == 201, r)


@test
def naming_policy(s, w, check):
    n, sink = w.flow(naming={"pattern": r"[a-z]+-[0-9]+\.log", "duplicates": "refuse"})
    other = w.name()
    s.channel(other, [("source", w.maker)])
    data = fresh()
    for bad in "x-1.log.old", "a-x-1.log", "X-1.log":
        r = s.publish(w.maker, data, n, other, name=bad)
        check("2.3", f"the whole of a name must match the pattern, so {bad!r} gets 422", r.status == 422, r)
    check("2.3", "if one channel refuses a name, nothing is published to any", s.call("GET", f"/v1/{other}/messages").json()["items"] == [])
    r = s.call("GET", f"/v1/~/staging/{fingerprint(data)}", w.maker)
    check("2.3", "a file whose name was refused stays in staging", r.text.strip() == str(len(data)), r)
    r = s.call("POST", f"/v1/~/staging/{fingerprint(data)}/publish?channel={n}&name=frob-1.log", w.maker)
    check("2.3", "it can be published under another name without sending it again", r.status == 201, r)
    message = r.lines()[0][1]
    s.ack(sink, w.eli, message, data)
    r = s.publish(w.maker, fresh(), n, name="frob-1.log")
    check("2.3", "with `refuse`, a name can be used once", r.status == 422, r)
    r = s.call("GET", f"/v1/-/util/preview?channel={n}&name=frob-1.log", w.maker)
    check("2.3", "`preview` says that a name is taken", r.status == 422, r)
    s.call("POST", f"/v1/{n}/messages/{message}/withdraw", w.maker, {"reason": "wrong"})
    r = s.publish(w.maker, fresh(), n, name="frob-1.log")
    check("2.3", "withdrawing a message frees its name", r.status == 201, r)

    n = w.name()
    s.channel(n, [("source", w.maker)], naming={"template": "{seq}_{date}_{time}_{publisher}_{name}", "time_zone": "Pacific/Kiritimati"})
    there = datetime.datetime.now(datetime.timezone(datetime.timedelta(hours=14)))
    said = s.call("GET", f"/v1/-/util/preview?channel={n}&name=a.log", w.maker)
    data = fresh()
    first = s.publish(w.maker, data, n, name="a.log")
    got = first.lines()[0][2]
    m = re.fullmatch(r"(\d+)_(\d{4}-\d\d-\d\d)_(\d{6})_source_a\.log", got)
    check("2.3", "a template builds the final name, and the reply has it", m, got)
    if m:
        named = datetime.datetime.strptime(m[2] + m[3], "%Y-%m-%d%H%M%S")
        check("2.3", "dates and times are in the time zone of the policy", abs(named - there.replace(tzinfo=None)) < datetime.timedelta(minutes=2), got)
        check("2.3", "`preview` answers in advance", said.text.split("_")[0] == m[1] and said.text.strip().endswith("_source_a.log"), said)
        r = s.call("POST", f"/v1/~/staging/{fingerprint(data)}/publish?channel={n}&name=a.log", w.maker)
        check("2.3", "a repeated request is recognised by the name that was supplied", r.status == 200 and r.text == first.text, r)
        numbers = [int(s.publish(w.maker, fresh(), n, name="b").lines()[0][2].split("_")[0]) for _ in range(3)]
        check("2.3", "{seq} rises by one with each message", numbers == [int(m[1]) + i for i in (1, 2, 3)], (m[1], numbers))
    for field, bad in ("pattern", "("), ("template", "{nothing}"), ("template", "fixed/{name}"), ("time_zone", "Nowhere/Land"), ("duplicates", "maybe"):
        r = s.call("POST", f"/v1/{w.a}/-/channels", body={"name": f"bad{w.count}", "purpose": "p", "team": "t", "naming": {field: bad}}, Accept="application/json")
        check("2.3", f"a naming policy with {field} {bad!r} is refused with 422", r.status == 422, r)

    n = w.name()
    s.channel(n, [("source", w.maker)], max_file_bytes=50)
    r = s.publish(w.maker, fresh(51), n)
    check("2.3", "a file above the channel's limit gets 413 when it is published", r.status == 413, r)
    r = s.publish(w.maker, fresh(50), n)
    check("2.3", "a file of just the channel's limit is accepted", r.status == 201, r)


# Section 3: the record

@test
def record(s, w, check):
    n, sink = w.flow(content="Lines of text", contact="Pat")
    c = s.call("GET", f"/v1/{n}").json()
    check("3.1", "a channel has its purpose, team, contact and content", (c["purpose"], c["team"], c.get("contact"), c.get("content")) == ("Testing", "Testers", "Pat", "Lines of text"), c)
    check("3.1", "a record says who created it", c["created_by"] == s.identity["admin"][0], c)
    check("3.1", "a record says when it was created", abs(when(c["created"]).timestamp() - time.time()) < 60, c)
    check("4.6", "min_days is 14, and max_days null, if nobody says", (c["retention"].get("min_days"), c["retention"].get("max_days")) == (14, None), c["retention"])
    for path, kind in (f"/v1/{w.a}/-/channels", "channel"), (f"/v1/{n}/publishers", "publisher"), (f"/v1/{n}/subscriptions", "subscription"):
        whole = {"name": "incomplete", "purpose": "p", "team": "t", **({} if kind == "channel" else {"accounts": [w.eli]})}
        for missing in "purpose", "team":
            for value in None, "":
                r = s.call("POST", path, body={**{k: v for k, v in whole.items() if k != missing}, **({} if value is None else {missing: value})}, Accept="application/json")
                check("3.1", f"a {kind} without a {missing} is refused with 422, which names the field", r.status == 422 and r.json().get("field") == missing, r)
        r = s.call("POST", path, body={**whole, "colour": "red"}, Accept="application/json")
        check("openapi", f"a {kind} with a field that does not exist is refused with 422", r.status == 422, r)

    # Notes
    for path in f"/v1/{n}", f"/v1/{n}/publishers/source", sink:
        r = s.call("POST", f"{path}/notes", w.stranger, {"text": "Ask Kim about this"})
        check("3.2", "whoever sees a record can add a note to it", r.status == 201, r)
        newest = s.call("GET", f"{path}/notes", w.nobody).json()["items"][0]
        check("3.2", "a note has its author and its time", newest["text"] == "Ask Kim about this" and newest["author"] == w.stranger and abs(when(newest["time"]).timestamp() - time.time()) < 60, newest)
        for method in "PUT", "PATCH", "DELETE":
            r = s.call(method, f"{path}/notes/{newest['id']}", body={"text": "x"})
            check("3.2", "a note cannot be edited or deleted", r.status in (404, 405), r)
        r = s.change(path, w.boss, team="Another team")
        newest = s.call("GET", f"{path}/notes").json()["items"][0]
        check("3.2", "a change to a record makes a note of who made it, and what was there before", r.status == 200 and "Testers" in newest["text"] and (w.boss in newest["text"] or newest["author"] == w.boss), newest)
    check("3.2", "a note needs a text", s.call("POST", f"/v1/{n}/notes", body={"text": ""}).status == 422)


@test
def following_up(s, w, check):
    n = w.name()
    s.channel(n, [("source", w.maker)], purpose="Weather from the coast", retention={"min_days": 1, "alert_after_days": 0.00001})
    sink = s.subscription(n, "sink", w.eli, purpose="Drawing the maps", team="Cartography", contact="Kim")
    data = fresh()
    s.send(w.maker, data, n)
    late = until(lambda: s.call("GET", sink).json()["health"] == "late", 10)
    check("5.1", "a subscription is late once something has waited for longer than the threshold", late, s.call("GET", sink))
    found = until(lambda: s.attention(kind="late", channel=n, subscription="sink") or s.attention(kind="late", channel=n.split("/")[1], subscription="sink"), 5)
    check("9.1", "a late subscription is among what needs attention", found and found[0].get("team") == "Cartography", s.attention(subscription="sink"))
    f = s.call("GET", f"{sink}/follow-up", w.nobody).json()
    check("3.3", "following up shows what the channel and the subscription are for", f.get("channel_purpose") == "Weather from the coast" and f["subscription"]["purpose"] == "Drawing the maps", f)
    check("3.3", "following up shows whom to ask", (f["subscription"]["team"], f["subscription"]["contact"]) == ("Cartography", "Kim"), f)
    check("3.3", "following up shows how many files wait, and until when they are safe", f["subscription"]["pending_messages"] == 1 and f["first_loss"] and 0.9 < (when(f["first_loss"]).timestamp() - time.time()) / 86400 < 1.1, f)
    check("3.3", "how often it collected is only shown after at least four visits", f["usual_interval_hours"] is None, f)
    check("3.3", "there is a draft that says what it is about", n in f["draft"] or "Weather from the coast" in f["draft"], f["draft"])

    until_then = (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(days=3)).strftime("%Y-%m-%dT%H:%M:%SZ")
    r = s.call("POST", f"{sink}/silence", w.eli, {"until": until_then, "note": "x"})
    check("9.2", "a subscriber cannot silence alerts", r.status == 403, r)
    r = s.call("POST", f"{sink}/silence", w.boss, {"until": until_then, "note": "The disk is broken"})
    check("3.3", "alerts can be silenced until a date", r.status == 200 and r.json()["silenced_until"] and when(r.json()["silenced_until"]) == when(until_then), r)
    check("5.1", "silencing does not change the health", r.json().get("health") == "late", r)
    check("3.3", "why it was silenced becomes a note", any("The disk is broken" in x["text"] for x in s.call("GET", f"{sink}/notes").json()["items"]))
    check("openapi", "whatever is silenced says so among what needs attention", all(i["silenced_until"] for i in s.attention(kind="late", subscription="sink", team="Cartography")))
    r = s.call("POST", f"{sink}/silence", w.boss, {"until": None, "note": "Fixed"})
    check("openapi", "null ends the silence", r.status == 200 and r.json()["silenced_until"] is None, r)

    s.change(sink, w.boss, contact="Alex")
    check("3.3", "when a contact is corrected, the old one stays in the notes", any("Kim" in x["text"] for x in s.call("GET", f"{sink}/notes").json()["items"]))
    r = s.call("POST", f"{sink}/end", w.boss, {"reason": "Nobody draws maps now"})
    check("3.3", "a subscription that is not needed can be ended, and the reason is kept", r.status == 200 and any("Nobody draws maps now" in x["text"] for x in s.call("GET", f"{sink}/notes").json()["items"]), r)
    check("3.3", "a channel whose last subscription ended has no readers", s.call("GET", f"/v1/{n}").json()["readers"] == 0)
    check("3.3", "a channel that is published to and has no readers needs attention", [i for i in s.attention(kind="no_readers") if n.endswith(i["channel"])], s.attention(kind="no_readers"))


@test
def reviews(s, w, check):
    n, sink = w.flow()
    months = s.call("GET", "/v1/-/settings").json().get("review_months")
    by = s.call("GET", sink).json()["review_by"]
    days = months and (datetime.date.fromisoformat(by) - datetime.date.today()).days / 30.4
    check("3.4", f"the first review is {months} months after a subscription was created", not months or abs(days - months) < 0.2, by)
    never = s.call("GET", s.subscription(n, "never", w.eli, review_by=None)).json()["review_by"]
    check("3.4", "reviews can be turned off for one subscription", never is None, never)
    yesterday = str(datetime.date.today() - datetime.timedelta(days=2))
    r = s.change(sink, review_by=yesterday)
    if check("openapi", "review_by can be set", r.status == 200, r):
        found = until(lambda: s.attention(kind="review_due", subscription="sink", team="Testers"), 5)
        check("3.4", "when its date passes, a subscription is flagged", found, s.attention(kind="review_due"))
        r = s.call("POST", f"{sink}/reconfirm", w.nobody, {"note": "x"})
        check("3.4", "somebody who has no part in it cannot confirm that it is needed", r.status == 403, r)
        before = len(s.call("GET", f"{sink}/notes").json()["items"])
        r = s.call("POST", f"{sink}/reconfirm", w.eli, {"note": "Still needed"})
        check("3.4", "a subscriber can confirm that it is needed, which sets the next date", r.status == 200 and r.json()["review_by"] > str(datetime.date.today()), r)
        notes = s.call("GET", f"{sink}/notes").json()["items"]
        check("3.4", "confirming leaves a note", len(notes) > before and any("Still needed" in x["text"] for x in notes), notes)


# Section 4: the life of a message

@test
def staging(s, w, check):
    n, sink = w.flow()
    data = fresh(1000)
    fp, at = fingerprint(data), f"/v1/~/staging/{fingerprint(data)}"
    check("4.1", "nothing is held of a file that was never sent", s.call("GET", at, w.maker).text.strip() == "0")
    r = s.call("PUT", f"{at}?name=report.csv", w.maker, data, port="transfer")
    check("6.1", "an upload gets 201", r.status == 201, r)
    check("4.1", "a staged file is not in any channel", s.ids(sink, w.eli) == [])
    listed = [x for x in s.call("GET", "/v1/~/staging", w.maker).lines() if x[0] == fp]
    check("6.1", "the staging area is listed as fingerprint, bytes, state, time and name", listed and listed[0][1:3] == ["1000", "staged"] and listed[0][4] == "report.csv", listed)
    check("4.1", "only its owner sees a staged file", all(x[0] != fp for x in s.call("GET", "/v1/~/staging", w.other_maker).lines()))
    r = s.stage(w.maker, data)
    check("4.5", "sending what is held gets 200, and `already held`", r.status == 200 and r.text.strip() == "already held", r)
    r = s.call("DELETE", at, w.maker, port="transfer")
    check("6.1", "a staged file can be discarded", r.status == 204 and s.call("DELETE", at, w.maker).status == 404, r)

    # What is refused, before and after it arrives
    digest = hashlib.sha256(data).hexdigest()
    r = s.call("PUT", f"/v1/~/staging/sha1-{hashlib.sha1(data).hexdigest()}-1000", w.maker, data)
    check("4.5", "an unknown algorithm gets 400, with those that are accepted", r.status == 400 and "sha256" in r.text, r)
    for what, bad in ("upper case", f"sha256-{digest.upper()}-1000"), ("too short a hash", f"sha256-{digest[:-2]}-1000"), ("a zero before the length", f"sha256-{digest}-01000"), ("no length", f"sha256-{digest}"):
        r = s.call("PUT", f"/v1/~/staging/{bad}", w.maker, data)
        check("4.5", f"a fingerprint with {what} gets 400", r.status == 400, r)
    r = s.call("PUT", f"/v1/~/staging/sha256-{digest}-999", w.maker, data)
    check("6.4", "a Content-Length that disagrees with the fingerprint gets 400", r.status == 400, r)
    wrong = fresh(1000)
    r = s.call("PUT", at, w.maker, wrong)
    check("4.1", "content that does not match gets 422", r.status == 422, r)
    check("4.1", "content that does not match is discarded", s.call("GET", at, w.maker).text.strip() == "0")
    r = s.call("PUT", at, w.nobody, data)
    check("4.1", "only a publisher may use staging", r.status == 403, r)
    r = s.call("GET", at, w.nobody)
    check("4.5", "only a publisher can ask whether a file is held", r.status == 403, r)

    empty = s.publish(w.maker, b"", n, name="empty")
    check("4.1", "an empty file can be published", empty.status == 201, empty)

    # Without a length
    c = s.connect("transfer")
    c.putrequest("PUT", at)
    c.putheader("Authorization", s.basic(w.maker))
    c.putheader("Transfer-Encoding", "chunked")
    c.endheaders()
    c.send(b"0\r\n\r\n")
    r = c.getresponse()
    check("6.4", "an upload without Content-Length gets 411", r.status == 411, r.status)
    c.close()


def answer_before_content(s, who, path, length, **headers):
    """Sends only the head of a request, asking for permission. Returns what comes back."""
    c = s.connect("transfer", timeout=10)
    c.putrequest("PUT", path)
    for k, v in {"Authorization": s.basic(who), "Content-Length": str(length), "Expect": "100-continue", **headers}.items():
        c.putheader(k, v)
    c.endheaders()
    line = c.sock.recv(65536).decode("latin-1").split("\r\n")[0]
    c.close()
    return line.split(" ", 1)[1] if " " in line else line


@test
def declining(s, w, check):
    n, _ = w.flow()
    data = fresh(100_000)
    path = f"/v1/~/staging/{fingerprint(data)}"
    got = answer_before_content(s, w.maker, path, len(data))
    check("6.1", "a client that waits for permission gets it", got.startswith("100"), got)
    s.stage(w.maker, data)
    got = answer_before_content(s, w.maker, path, len(data))
    check("6.1", "a file that is held is declined before any of it is sent", got.startswith("200"), got)
    got = answer_before_content(s, w.nobody, path, len(data))
    check("6.1", "an upload that is refused is refused before any of it is sent", got.startswith("403"), got)
    got = answer_before_content(s, w.maker, f"/v1/~/staging/sha256-{'0' * 64}-{10 ** 16}", 10 ** 16)
    check("4.1", "a file for which there is no room is refused before any of it is sent", got[:3] in ("507", "413"), got)

    # The shortcut
    scope = s.call("GET", "/v1/-/settings").json().get("upload_shortcut")
    s.publisher(n, "source2", w.other_maker)
    far = f"{w.b}/far{w.count}"
    s.channel(far, [("source", w.stranger)])
    ask = lambda who: s.call("GET", path, who).text.strip()
    if scope == "group":
        check("4.5", "with `group`, an account of the same group is told that a file is held", ask(w.other_maker) == str(len(data)), ask(w.other_maker))
        check("4.5", "with `group`, another group is not told that a file is held", ask(w.stranger) == "0", ask(w.stranger))
        r = s.call("PUT", path, w.stranger, data)
        check("4.5", "with `group`, another group sends the file in full, with no sign that it was there", r.status == 201 and "held" not in r.text, r)
    else:
        print(f"  not tested, because upload_shortcut is {scope}: 4.5, what groups are told")
    message = s.publish(w.other_maker, data, n, name="quoted").lines()[0][1]
    record = s.call("GET", f"/v1/{n}/messages/{message}").json()
    check("4.5", "a message whose content was declared and not uploaded is marked", record["declared_only"] is (scope == "group" or scope == "server"), record)


@test
def interrupted_uploads(s, w, check):
    n, _ = w.flow()
    data = fresh(3_000_000)
    path, length = f"/v1/~/staging/{fingerprint(data)}", len(data)
    ask = lambda who=w.maker: s.call("PUT", path, who, b"", port="transfer", Content_Range=f"bytes */{length}")
    r = ask()
    check("4.2", "a client can ask before it sends anything", r.status == 200 and r.text.strip() == "0", r)
    r = ask(w.nobody)
    check("4.2", "asking gets the refusal that the upload would get", r.status == 403, r)

    def break_off(start, end):
        c = s.connect("transfer")
        c.putrequest("PUT", path)
        c.putheader("Authorization", s.basic(w.maker))
        c.putheader("Content-Length", str(length - start))
        if start:
            c.putheader("Content-Range", f"bytes {start}-{length - 1}/{length}")
        c.endheaders()
        c.send(data[start:end])
        time.sleep(0.5)
        c.close()
        time.sleep(0.5)
        return int(s.call("GET", path, w.maker, port="transfer").text)

    held = break_off(0, 1_000_000)
    check("4.2", "what arrived before a break is kept", 0 < held <= 1_000_000, held)
    r = ask()
    check("4.2", "asking says how much is held", r.status == 200 and r.text.strip() == str(held), r)
    listed = [x for x in s.call("GET", "/v1/~/staging", w.maker).lines() if x[0] == fingerprint(data)]
    check("openapi", "a partial upload is listed as `partial`", listed and listed[0][2] == "partial", listed)
    r = s.call("POST", f"{path}/publish?channel={n}&name=x", w.maker)
    check("4.1", "a partial file cannot be published", 400 <= r.status < 500, r)
    resume = lambda start, content: s.call("PUT", path, w.maker, content, port="transfer", Content_Range=f"bytes {start}-{start + len(content) - 1}/{length}")
    r = resume(held + 1000, data[held + 1000:])
    check("6.4", "an offset beyond what is held gets 409", r.status == 409, r)
    again = break_off(0, 100_000)
    check("4.5", "starting again from an earlier point keeps what had arrived beyond it", again == held, (held, again))
    r = resume(held, data[held:])
    check("4.2", "a broken upload can be finished", r.status == 201, r)
    message = s.send(w.maker, data, n)
    r = s.call("GET", f"/v1/{n}/messages/{message}/content")
    check("4.2", "a file that arrived in parts is whole", r.body == data, len(r.body))

    data = fresh(1000)
    path, length = f"/v1/~/staging/{fingerprint(data)}", 1000
    c = s.connect("transfer")
    c.putrequest("PUT", path)
    c.putheader("Authorization", s.basic(w.maker))
    c.putheader("Content-Length", "1000")
    c.endheaders()
    c.send(b"x" * 500)
    time.sleep(0.5)
    c.close()
    time.sleep(0.5)
    r = resume(500, data[500:])
    check("4.2", "a damaged partial can never be committed", r.status == 422, r)
    r = s.stage(w.maker, data)
    check("4.2", "after that, the file can be sent from the beginning", r.status == 201, r)


@test
def publishing(s, w, check):
    n, sink = w.flow()
    other, closed_to_us = w.name(), w.name()
    s.channel(other, [("source", w.maker)], [("sink", w.eli)])
    s.channel(closed_to_us, [("source", w.other_maker)], [("sink", w.eli)])
    data = fresh()
    r = s.publish(w.maker, data, n, closed_to_us, name="x")
    check("4.1", "an account must be allowed to publish to every channel named", r.status == 403, r)
    check("4.1", "publishing is all or nothing", s.ids(sink, w.eli) == [], s.ids(sink, w.eli))
    r = s.publish(w.maker, data, n, f"{w.a}/nothing", name="x")
    check("6.4", "a channel that does not exist gets 404", r.status == 404 and s.ids(sink, w.eli) == [], r)
    first = s.publish(w.maker, data, n, other, name="x", body="Two channels, one file: ü")
    check("6.1", "a file can be published to several channels at once", first.status == 201 and [x[0] for x in first.lines()] == [n, other] and len({x[1] for x in first.lines()}) == 2, first)
    again = lambda q: s.call("POST", f"/v1/~/staging/{fingerprint(data)}/publish?{q}", w.maker, "Two channels, one file: ü")
    r = again(f"channel={n}&channel={other}&name=x")
    check("4.1", "repeating a request returns the original result", r.status == 200 and r.text == first.text, r)
    check("4.1", "repeating a request publishes nothing more", len(s.ids(sink, w.eli)) == 1)
    r = again(f"channel={n}&name=x")
    check("4.1", "changing the channels gets 409", r.status == 409, r)
    r = again(f"channel={n}&channel={other}&name=y")
    check("4.1", "changing the name gets 409", r.status == 409, r)
    r = s.call("POST", f"/v1/~/staging/{fingerprint(data)}/publish?channel={n}&channel={other}&name=x", w.maker, "Another description")
    check("4.1", "changing the description gets 409", r.status == 409, r)
    s.stage(w.maker, data)
    r = again(f"channel={n}&name=x")
    check("4.1", "after staging it again, the same content is a new message", r.status == 201 and r.lines()[0][1] != first.lines()[0][1], r)
    got = s.waiting(sink, w.eli, "").lines()
    shown = json.loads(s.call("GET", f"{sink}/messages", w.eli, port="transfer", Accept="application/json").body)
    check("6.1", "a description is kept with the message", shown[0].get("description") == "Two channels, one file: ü", shown[0])
    check("6.1", "a list has ID, fingerprint, time, publisher and filename, separated by tabs", len(got[0]) == 5 and got[0][1] == fingerprint(data) and got[0][3:] == ["source", "x"] and re.fullmatch(r"\d{4}-\d\d-\d\dT[\d:.]+Z", got[0][2]), got[0])

    unnamed = fresh()
    r = s.publish(w.maker, unnamed, n)
    check("6.1", "without a name, the fingerprint is used", r.status == 201 and r.lines()[0][2] == fingerprint(unnamed), r)
    named = fresh()
    s.call("PUT", f"/v1/~/staging/{fingerprint(named)}?name=given.txt", w.maker, named)
    r = s.call("POST", f"/v1/~/staging/{fingerprint(named)}/publish?channel={n}", w.maker)
    check("6.1", "the name can be given when uploading", r.status == 201 and r.lines()[0][2] == "given.txt", r)
    r = s.publish(w.maker, fresh(), n, name="long", body="ü" * 1000)
    check("6.1", "a description can have 1,000 characters", r.status == 201, r)
    r = s.publish(w.maker, fresh(), n, name="long", body="x" * 1001)
    check("6.1", "a description of 1,001 characters is refused", 400 <= r.status < 500, r)

    s.publisher(n, "another", w.maker)
    data = fresh()
    r = s.publish(w.maker, data, n, name="x")
    check("6.1", "an account with several publishers on a channel must name one", 400 <= r.status < 500, r)
    r = s.publish(w.maker, data, f"{n}:another", name="x")
    check("6.1", "it can name one", r.status == 201 and s.waiting(sink, w.eli).lines()[-1][3] == "another", r)

    # The same request many times at once
    data = fresh()
    s.stage(w.maker, data)
    q = f"/v1/~/staging/{fingerprint(data)}/publish?channel={other}&name=race"
    with concurrent.futures.ThreadPoolExecutor(8) as pool:
        replies = list(pool.map(lambda _: s.call("POST", q, w.maker), range(8)))
    check("4.1", "the same request, made many times at once, publishes once", len({r.text for r in replies}) == 1 and sum(r.status == 201 for r in replies) == 1, replies)


@test
def quota(s, w, check):
    who = s.account(f"{w.a}/small{w.count}", staging_quota_bytes=1000)
    n, _ = w.flow()
    s.publisher(n, "small", who)
    check("4.1", "a file within the quota is accepted", s.stage(who, fresh(900)).status == 201)
    r = s.stage(who, fresh(200))
    check("4.1", "a file that would go beyond the quota gets 413", r.status == 413, r)
    r = s.call("GET", "/v1/-/util/policy/staging_quota_bytes", who)
    check("6.6", "`policy` has the quota of the caller", r.text.strip() == "1000", r)


@test
def withdrawing(s, w, check):
    n, sink = w.flow()
    other = w.name()
    s.channel(other, [("source", w.maker)], [("sink", w.eli)])
    s.subscription(n, "quick", w.second)
    data = fresh()
    r = s.publish(w.maker, data, n, other, name="wrong")
    message, elsewhere = (x[1] for x in r.lines())
    s.ack(f"/v1/{n}/subscriptions/quick", w.second, message, data)
    path = f"/v1/{n}/messages/{message}"
    r = s.call("POST", f"{path}/withdraw", w.eli, {"reason": "x"})
    check("4.4", "a subscriber cannot withdraw a message", r.status == 403, r)
    for body in {}, {"reason": ""}:
        r = s.call("POST", f"{path}/withdraw", w.maker, body)
        check("4.4", "whoever withdraws a message must say why", r.status == 422, r)
    r = s.call("POST", f"{path}/withdraw", w.maker, {"reason": "It had names in it"})
    check("4.4", "its publisher can withdraw a message", r.status == 200, r)
    m = s.call("GET", path).json()
    states = {d["subscription"].split("/")[-1]: d["state"] for d in m["deliveries"]}
    check("4.4", "the record of a withdrawn message remains, with who had collected it", states == {"sink": "cancelled", "quick": "acknowledged"} and m["withdrawn"] and m["withdrawn_by"] == w.maker and m["withdrawal_reason"] == "It had names in it", m)
    check("4.4", "whoever has not collected it is no longer owed it", s.ids(sink, w.eli) == [])
    r = s.call("GET", f"{sink}/messages/{message}/content", w.eli)
    check("4.4", "its content is no longer served", r.status == 410, r)
    check("4.4", "why it was withdrawn becomes a note on the channel", any("It had names in it" in x["text"] for x in s.call("GET", f"/v1/{n}/notes").json()["items"]))
    check("4.4", "it is still in another channel", s.ids(f"/v1/{other}/subscriptions/sink", w.eli) == [elsewhere])
    again = f"/v1/~/staging/{fingerprint(data)}/publish?channel={n}&channel={other}&name=wrong"
    r = s.call("POST", again, w.maker)
    check("4.4", "repeating the original request gets 409", r.status == 409, r)
    s.stage(w.maker, data)
    r = s.call("POST", again, w.maker)
    check("4.4", "staging the file again makes a new start", r.status == 201, r)
    r = s.call("POST", f"/v1/{n}/messages/{r.lines()[0][1]}/withdraw", w.boss, {"reason": "x"})
    check("4.4", "whoever manages the channel can withdraw a message", r.status == 200, r)


@test
def retention_settings(s, w, check):
    make = lambda **r: s.call("POST", f"/v1/{w.a}/-/channels", body={"name": w.name("r").split("/")[1], "purpose": "p", "team": "t", "retention": r}, Accept="application/json")
    for good in {"min_days": 0}, {"min_days": 0, "max_days": 1}, {"min_days": 5, "max_days": 5}, {"min_days": 10, "alert_after_days": 10}:
        r = make(**good)
        check("4.6", f"retention can be {good}", r.status == 201 and all(r.json()["retention"][k] == v for k, v in good.items()), r)
    for bad in {"min_days": 6, "max_days": 5}, {"min_days": -1}, {"min_days": 3651}, {"max_days": 0}, {"min_days": 2, "alert_after_days": 3}, {"min_days": 1.5}, {"min_days": "1"}:
        r = make(**bad)
        check("4.6", f"retention cannot be {bad}, which gets 422", r.status == 422, r)


@test
def clock(s, w, check):
    r = s.call("GET", "/v1/-/clock").json()
    check("4.7", "the clock is trusted, so no jump is shown", r["jump_seconds"] == 0 and r["accepted_at"] is None, r)
    r = s.call("POST", "/v1/-/clock/accept")
    check("4.7", "there is nothing to accept, which gets 409", r.status == 409, r)
    check("9.2", "only an administrator sees the clock", s.call("GET", "/v1/-/clock", w.boss).status == 403)


# Section 5: noticing silence

@test
def health(s, w, check):
    n = w.name()
    s.channel(n, [("source", w.maker)], retention={"min_days": 1, "alert_after_days": 0.00003})
    sink = s.subscription(n, "sink", w.eli)
    get = lambda: s.call("GET", sink).json()
    check("5.1", "a subscription with nothing to collect is current", get()["health"] == "current" and get()["last_seen"] is None, get())
    s.ids(sink, w.eli)
    seen = get()["last_seen"]
    seen = seen or until(lambda: get()["last_seen"], 40)
    check("5.1", "the time of the last request is shown within 30 seconds, even if there was nothing", seen and abs(when(seen).timestamp() - time.time()) < 60, get())
    data = fresh()
    message = s.send(w.maker, data, n)
    x = get()
    check("5.1", "it shows how much waits, and since when", (x["pending_messages"], x["pending_bytes"]) == (1, 100) and x["oldest_pending"], x)
    until(lambda: get()["health"] == "late", 10)
    s.call("GET", f"{sink}/messages/{message}/content", w.eli)
    check("5.1", "fetching proves nothing, so it stays late", get()["health"] == "late" and get()["last_fetched"], get())
    s.ack(sink, w.eli, message, data)
    x = get()
    check("5.1", "acknowledging makes it current", x["health"] == "current" and x["last_acknowledged"] and x["pending_messages"] == 0, x)
    s.send(w.maker, fresh(), n)
    time.sleep(3.5)
    whole = s.call("GET", s.subscription(n, "whole", w.eli, backlog=True)).json()
    check("5.1", "a file of the backlog counts as waiting only from when the subscription was created", whole["pending_messages"] == 2 and whole["health"] == "current" or whole["pending_messages"] == 2 and when(whole["oldest_pending"]) >= when(whole["created"]), whole)
    r = s.change(f"{n and '/v1/' + n}/subscriptions/whole", backlog=False)
    check("5.1", "whether it began with a backlog cannot be changed", 400 <= r.status < 500, r)


@test
def courtesy(s, w, check):
    n = w.name()
    s.channel(n, [("source", w.maker)], retention={"min_days": 1, "alert_after_days": 0.00001})
    old, new = fresh(), fresh()
    first = s.send(w.maker, old, n)
    everything = s.subscription(n, "everything", w.eli, courtesy=True, backlog=True)
    later = s.subscription(n, "later", w.eli, courtesy=True)
    second = s.send(w.maker, new, n)
    check("5.1", "with a backlog, a courtesy subscription shows everything", s.ids(everything, w.eli) == [first, second], s.ids(everything, w.eli))
    check("5.1", "without one, it shows everything since it was created", s.ids(later, w.eli) == [second], s.ids(later, w.eli))
    r = s.call("GET", f"{everything}/messages/{first}/content", w.eli, port="transfer")
    check("5.1", "a file can be fetched through it", r.status == 200 and r.body == old, r.status)
    r = s.ack(everything, w.eli, first, old)
    check("5.1", "there is nothing to acknowledge, and trying to is refused", 400 <= r.status < 500, r)
    check("5.1", "listing it always shows everything", s.ids(everything, w.eli) == [first, second])
    check("5.1", "with `after`, it shows only what is newer", s.ids(everything, w.eli, f"?after={first}") == [second])
    time.sleep(2)
    x = s.call("GET", everything).json()
    check("5.1", "it is never late, and nothing waits", x["health"] == "current" and x["pending_messages"] == 0, x)
    check("5.1", "it is on record when it last asked, and last fetched", x["last_seen"] and x["last_fetched"], x)
    check("5.1", "it is reviewed only if somebody sets a date", x["review_by"] is None, x)
    check("5.1", "it does not count as a reader", s.call("GET", f"/v1/{n}").json()["readers"] == 0)
    make = lambda **r: s.call("POST", f"/v1/{n}/subscriptions", body={"name": f"x{secrets.token_hex(2)}", "purpose": "p", "team": "t", "accounts": [w.eli], "courtesy": True, **r})
    check("5.1", "it cannot be a queue", make(queue=True).status == 422)
    check("5.1", "nothing can be said to depend on it", make(depends="Billing").status == 422)
    r = s.change(everything, courtesy=False)
    check("5.1", "it cannot become an ordinary subscription", 400 <= r.status < 500, r)
    s.subscription(n, "a-real-one", w.eli)
    order = [x["name"] for x in s.call("GET", f"/v1/{n}/impact").json()["subscriptions"]]
    check("5.1", "in a channel's impact, courtesies come after those who would miss it", order[0] == "a-real-one" and len(order) == 3, order)


@test
def overdue(s, w, check):
    n = w.name()
    s.channel(n)
    s.publisher(n, "quiet", w.maker, expected_gap_hours=0.0005)
    s.publisher(n, "patient", w.maker)
    get = lambda p: s.call("GET", f"/v1/{n}/publishers/{p}").json()
    check("5.2", "a publisher that never published is overdue, counting from when it was created", until(lambda: get("quiet")["overdue"], 6), get("quiet"))
    check("5.2", "a publisher that declares no gap is never overdue", get("patient")["overdue"] is False)
    check("9.1", "an overdue publisher is among what needs attention", s.attention(kind="overdue", publisher="quiet"))
    r = s.publish(w.maker, fresh(), f"{n}:patient", name="x")
    check("5.2", "being overdue belongs to the publisher, and not to the channel", r.status == 201 and get("quiet")["overdue"], get("quiet"))
    s.publish(w.maker, fresh(), f"{n}:quiet", name="x")
    check("5.2", "publishing ends it", get("quiet")["overdue"] is False and get("quiet")["last_published"], get("quiet"))
    until(lambda: get("quiet")["overdue"], 6)
    s.change(f"/v1/{n}", stage="closed", notice="")
    check("5.4", "nobody is overdue on a closed channel", get("quiet")["overdue"] is False, get("quiet"))


@test
def stages(s, w, check):
    n, sink = w.flow()
    data = fresh()
    message = s.send(w.maker, data, n)
    r = s.change(f"/v1/{n}", w.boss, stage="deprecated", notice="Use another from July")
    check("5.4", "a channel can be deprecated, with a notice", r.status == 200 and r.json()["stage"] == "deprecated", r)
    told = lambda r: "Use another from July" in " ".join(r.headers.get_all("Panama-Notice") or [])
    r = s.publish(w.maker, fresh(), n, name="x")
    check("5.4", "a deprecated channel can be published to, with the notice in a header", r.status == 201 and told(r), (r, r.headers.get("Panama-Notice")))
    r = s.waiting(sink, w.eli)
    check("5.4", "a deprecated channel can be collected from, with the notice in a header", r.status == 200 and told(r), r.headers.get("Panama-Notice"))

    s.change(f"/v1/{n}", w.boss, stage="closed")
    r = s.publish(w.maker, fresh(), n, name="x")
    check("5.4", "publishing to a closed channel gets 410, with the notice in the error", r.status == 410 and "Use another from July" in r.text, r)
    r = s.waiting(sink, w.eli)
    check("5.4", "what is owed can still be collected from a closed channel, with the notice", len(r.lines()) == 2 and told(r) and s.call("GET", f"{sink}/messages/{message}/content", w.eli).body == data, r)
    more = {"purpose": "p", "team": "t", "accounts": [w.eli]}
    r = s.call("POST", f"/v1/{n}/subscriptions", body={"name": "new", **more})
    check("5.4", "a closed channel takes no new subscriptions", r.status == 410, r)
    r = s.call("POST", f"/v1/{n}/publishers", body={"name": "new", **more})
    check("5.4", "a closed channel takes no new publishers", r.status == 410, r)

    s.change(f"/v1/{n}", w.boss, stage="archived")
    r = s.waiting(sink, w.eli)
    check("5.4", "nothing can be collected from an archived channel", r.status == 410 and "Use another from July" in r.text, r)
    states = [d["state"] for d in s.call("GET", f"/v1/{n}/messages/{message}").json()["deliveries"]]
    check("5.4", "archiving cancels what was owed, and the records remain", states == ["cancelled"], states)
    r = s.change(f"/v1/{n}", w.boss, stage="active", notice="")
    check("5.4", "a channel can go from any stage to any other", r.status == 200, r)
    check("5.4", "opening it again does not bring back what was cancelled", s.waiting(sink, w.eli).lines() == [])
    r = s.publish(w.maker, fresh(), n, name="x")
    check("5.4", "after that it works as before, with no notice", r.status == 201 and not r.headers.get("Panama-Notice"), r)
    x = s.call("GET", f"/v1/{n}/impact", w.nobody).json()
    check("5.4", "its impact has every publisher and subscription", [p["name"] for p in x["publishers"]] == ["source"] and [p["name"] for p in x["subscriptions"]] == ["sink"], x)


@test
def ending(s, w, check):
    n, sink = w.flow()
    data = fresh()
    message = s.send(w.maker, data, n)
    for path in sink, f"/v1/{n}/publishers/source":
        for body in {}, {"reason": ""}:
            r = s.call("POST", f"{path}/end", w.boss, body)
            check("5.5", "ending needs a reason", r.status == 422, r)
    r = s.call("POST", f"{sink}/end", w.second, {"reason": "x"})
    check("5.5", "somebody who has no part in a subscription cannot end it", r.status == 403, r)
    r = s.call("POST", f"/v1/{n}/publishers/source/end", w.maker, {"reason": "x"})
    check("5.5", "a publisher cannot end itself, which is for whoever manages the channel", r.status == 403, r)
    r = s.call("POST", f"{sink}/end", w.eli, {"reason": "Not needed"})
    check("5.5", "a subscriber can end the subscription", r.status == 200 and r.json()["ended"], r)
    states = [d["state"] for d in s.call("GET", f"/v1/{n}/messages/{message}").json()["deliveries"]]
    check("5.5", "what it was owed is cancelled, and not missed", states == ["cancelled"] and s.call("GET", sink).json()["missed_messages"] == 0, states)
    r = s.waiting(sink, w.eli)
    check("6.4", "collecting from a subscription that ended gets 410", r.status == 410, r)
    r = s.change(sink, team="x")
    check("5.5", "a subscription that ended can no longer be changed", r.status == 409, r)
    check("5.5", "its record and notes remain", s.call("GET", sink).status == 200 and s.call("GET", f"{sink}/notes").json()["items"])
    r = s.call("POST", f"/v1/{n}/subscriptions", body={"name": "sink", "purpose": "p", "team": "t", "accounts": [w.eli]})
    check("5.5", "the name of a subscription that ended cannot be used again", r.status == 409, r)
    s.stage(w.maker, new := fresh())
    r = s.call("POST", f"/v1/{n}/publishers/source/end", w.boss, {"reason": "Replaced"})
    check("5.5", "whoever manages the channel can end a publisher", r.status == 200, r)
    r = s.call("POST", f"/v1/~/staging/{fingerprint(new)}/publish?channel={n}", w.maker)
    check("9.2", "a file that was staged before the role was lost cannot be published", 400 <= r.status < 500, r)
    check("6.4", "publishing through a publisher that has ended gets 410", r.status == 410, r)
    r = s.call("POST", f"/v1/{n}/publishers", body={"name": "source", "purpose": "p", "team": "t", "accounts": [w.maker]})
    check("5.5", "the name of a publisher that ended cannot be used again", r.status == 409, r)
    r = s.call("POST", f"{sink}/notes", w.nobody, {"text": "They moved to another system"})
    check("3.2", "a note can still be added to a record that has ended", r.status == 201, r)
    r = s.change(f"/v1/{n}/publishers/source", team="x")
    check("5.5", "a publisher that ended can no longer be changed", r.status == 409, r)
    impact = s.call("GET", f"/v1/{n}/impact").json()
    check("5.4", "whatever has ended is not in the impact", impact["publishers"] == [] and impact["subscriptions"] == [], impact)


@test
def history(s, w, check):
    n, sink = w.flow()
    sent = [s.send(w.maker, d, n, name=f"f{i}") for i, d in enumerate([fresh(), fresh(), fresh()])]
    items = s.call("GET", f"/v1/{n}/messages", w.nobody).json()["items"]
    check("5.6", "every message is listed, newest first, for whoever sees the channel", [m["message"] for m in items] == sent[::-1], items)
    check("5.6", "fingerprints are not for everybody", all(m["fingerprint"] is None for m in items), items)
    for who in "admin", w.maker, w.eli:
        items = s.call("GET", f"/v1/{n}/messages", who).json()["items"]
        check("5.6", "administrators, publishers and subscribers see fingerprints", all(m["fingerprint"] for m in items), who)
    m = s.call("GET", f"/v1/{n}/messages/{sent[0]}", w.nobody).json()
    check("5.6", "one message does not give away its fingerprint either", m["fingerprint"] is None, m)
    check("5.6", "it says what became of it at each subscription", [(d["subscription"].split("/")[-1], d["state"]) for d in m["deliveries"]] == [("sink", "pending")], m)


# Section 6: transfer

@test
def ports(s, w, check):
    """Which port offers what, by the description's own words."""
    offered = re.compile(r"/v1/~/staging|/v1/~/work|/v1/-/util/|/v1/~$|/v1/~/subscriptions$|/v1/~/credentials|/help/|/files/|.*/subscriptions/\{subscription\}/(messages|claim|work)")
    n, sink = w.flow()
    fill = {"group": w.a, "channel": n.split("/")[1], "subscription": "sink", "publisher": "source", "account": "eli", "page": "index.md", "file": "panama.sh", "key": "max_wait_seconds",
            "fingerprint": fingerprint(fresh())}
    for method, path, _ in s.description.operations():
        if method != "GET":
            continue
        real = re.sub(r"\{(\w+)\}", lambda m: fill.get(m[1], "x"), path)
        if not offered.match(path):
            r = s.call("GET", real, "admin", port="transfer", described=False)
            check("9.3", f"the transfer port does not offer {path}", r.status == 404, r)
        elif "{message}" not in path and "{item}" not in path:
            r = s.call("GET", real, "admin", port="transfer")
            check("9.3", f"the transfer port offers {path}", r.status in (200, 400, 403) or path.endswith("/filename") and r.status == 422, r)
    for port in "transfer", "management":
        check("9.6", "the help needs no identity, on either port", s.call("GET", "/help/index.md", None, port=port).status == 200)
        check("6.0", "the shell client can be had from either port", s.call("GET", "/files/panama.sh", None, port=port).body.startswith(b"#!/bin/sh"))
        check("6.4", "a page that is not there is a 404", s.call("GET", "/help/nothing.md", None, port=port).status == 404)


@test
def collecting(s, w, check):
    n, sink = w.flow()
    data = fresh(1000)
    message = s.send(w.maker, data, n, name="report.html")
    path = f"{sink}/messages/{message}"
    r = s.waiting(sink, w.nobody)
    check("6.4", "an account that is no subscriber gets 403", r.status == 403, r)
    r = s.call("GET", f"{path}/content", w.eli, port="transfer")
    check("6.1", "a subscriber can fetch a file", r.status == 200 and r.body == data, r.status)
    check("6.3", "a file is sent as a download", (r.headers.get("Content-Disposition") or "").startswith("attachment") and "report.html" in r.headers["Content-Disposition"] and "html" not in r.kind(), dict(r.headers))
    check("6.1", "fetching does not remove anything", s.ids(sink, w.eli) == [message])
    r = s.call("GET", f"{path}/content", w.eli, port="transfer", Range="bytes=100-199")
    check("6.1", "part of a file can be fetched", r.status == 206 and r.body == data[100:200] and r.headers["Content-Range"] == "bytes 100-199/1000", (r.status, dict(r.headers)))
    r = s.call("GET", f"{path}/content", w.eli, port="transfer", Range="bytes=900-")
    check("6.1", "a broken download can be finished", r.status == 206 and r.body == data[900:], r.status)
    r = s.call("GET", f"{path}/content", w.eli, port="transfer", Range="bytes=1000-")
    check("openapi", "a range beyond the end gets 416", r.status == 416, r)
    c = s.connect("transfer")
    c.request("HEAD", f"{path}/content", headers={"Authorization": s.basic(w.eli)})
    r = c.getresponse()
    check("6.1", "HEAD is refused, because it would record a collection that never happened", 400 <= r.status < 500, r.status)
    c.close()

    d = s.call("GET", f"/v1/{n}/messages/{message}").json()["deliveries"][0]
    check("4.3", "the first and latest fetch are recorded, and it is still pending", d["state"] == "pending" and d["first_fetched"] and d["last_fetched"], d)
    r = s.ack(sink, w.eli, message, fresh(1000))
    check("6.1", "acknowledging with a wrong fingerprint gets 422", r.status == 422, r)
    check("6.1", "after that it is still pending", s.ids(sink, w.eli) == [message])
    r = s.call("POST", f"{path}/ack", w.eli, port="transfer")
    check("openapi", "acknowledging needs a fingerprint", r.status == 400, r)
    r = s.ack(sink, w.eli, message, data)
    check("6.1", "acknowledging with the right one gets 200", r.status == 200, r)
    check("6.1", "after that it is gone from the list", s.ids(sink, w.eli) == [])
    check("6.1", "repeating a correct acknowledgement succeeds", s.ack(sink, w.eli, message, data).status == 200)
    r = s.ack(sink, w.eli, "nothing", data)
    check("6.4", "a message that does not exist gets 404", r.status == 404, r)
    r = s.waiting(sink, w.eli)
    check("6.1", "an empty list is an empty reply, and 200", r.status == 200 and r.body == b"", r)

    three = [s.send(w.maker, fresh(), n) for _ in range(3)]
    check("6.1", "the oldest is listed first", s.ids(sink, w.eli) == three)
    check("6.1", "`after` leaves out everything up to that message", s.ids(sink, w.eli, f"?after={three[0]}") == three[1:])
    r = s.waiting(sink, w.eli, "?after=nothing")
    check("openapi", "`after` with an ID that is not on record gets 404", r.status == 404, r)
    r = s.waiting(sink, w.eli, "?wait=61")
    check("6.1", "waiting for longer than 60 seconds is refused with 400", r.status == 400, r)

    with concurrent.futures.ThreadPoolExecutor(1) as pool:
        for method, path, new in ("GET", f"{sink}/messages?wait=20&after={three[2]}", True), ("GET", f"{sink}/messages?wait=2&after={three[2]}", False):
            if not new:
                path = path.replace(three[2], s.ids(sink, w.eli)[-1])
            start = time.monotonic()
            held = pool.submit(s.call, method, path, w.eli, port="transfer")
            time.sleep(1)
            if new:
                fourth = s.send(w.maker, fresh(), n)
            r, took = held.result(), time.monotonic() - start
            if new:
                check("6.1", "`wait` holds a request until something is there", took < 5 and [x[0] for x in r.lines()] == [fourth], (took, r))
            else:
                check("6.1", "`wait` ends with an empty list when the time is up", 1.5 < took < 5 and r.status == 200 and not r.body, (took, r))


@test
def queue(s, w, check):
    n = w.name()
    s.channel(n, [("source", w.maker)])
    jobs = s.subscription(n, "jobs", w.eli, w.second, queue=True)
    s.subscription(n, "archive", w.nobody)
    claim = lambda who, q="": s.call("POST", f"{jobs}/claim{q}", who, port="transfer")
    r = claim(w.eli)
    check("6.2", "an empty queue gets 204", r.status == 204, r)
    data = [fresh(1000) for _ in range(3)]
    sent = [s.send(w.maker, d, n, name=f"job{i}") for i, d in enumerate(data)]
    r = s.call("GET", f"{jobs}/messages/{sent[0]}/content", w.eli)
    check("6.2", "a message of a queue must be claimed before it is fetched", r.status == 409, r)
    r = s.ack(jobs, w.eli, sent[0], data[0])
    check("6.2", "a message of a queue must be claimed before it is acknowledged", r.status == 409, r)
    r = claim(w.eli, "?worker=node-7")
    got = r.lines()[0] if r.status == 200 else []
    check("6.2", "claiming gives the oldest message", r.status == 200 and got[1:4] == [f"{n}/jobs", sent[0], fingerprint(data[0])] and got[5:] == [w.eli, "node-7", "job0"], r)
    item = got[0]
    check("6.2", "what is claimed is no longer listed", s.ids(jobs, w.second) == sent[1:])
    check("6.2", "other subscriptions are not affected", s.ids(f"/v1/{n}/subscriptions/archive", w.nobody) == sent)
    r = s.call("GET", f"/v1/~/work/{item}/content", w.eli, port="transfer")
    check("6.2", "whoever claimed it can fetch it", r.status == 200 and r.body == data[0], r.status)
    r = s.call("GET", f"/v1/~/work/{item}/content", w.eli, port="transfer", Range="bytes=0-9")
    check("6.2", "or part of it", r.status == 206 and r.body == data[0][:10], r.status)
    check("6.2", "nobody else can fetch it", s.call("GET", f"/v1/~/work/{item}/content", w.second).status == 404)
    check("6.2", "nobody else can finish it", s.call("DELETE", f"/v1/~/work/{item}", w.second).status == 404)
    check("6.2", "it is in the work area, for a worker that lost the reply", [x[0] for x in s.call("GET", "/v1/~/work", w.eli).lines()].count(item) == 1)
    seen = s.call("GET", f"{jobs}/work", w.second).lines()
    check("6.2", "subscribers see who has what", [(x[0], x[5], x[6]) for x in seen] == [(item, w.eli, "node-7")], seen)
    x = s.call("GET", jobs).json()
    check("6.2", "unfinished work counts as pending", (x["pending_messages"], x["claimed_messages"]) == (3, 1), x)
    check("4.3", "a message is `claimed` meanwhile", "claimed" in [d["state"] for d in s.call("GET", f"/v1/{n}/messages/{sent[0]}").json()["deliveries"]])

    r = s.call("POST", f"{jobs}/messages/{sent[0]}/requeue", w.nobody)
    check("6.2", "somebody who has no part in it cannot queue work again", r.status == 403, r)
    r = s.call("POST", f"{jobs}/messages/{sent[0]}/requeue", w.second)
    check("6.2", "any subscriber can queue it again", r.status == 204, r)
    check("6.2", "it is back in its original place", s.ids(jobs, w.eli) == sent)
    check("6.2", "its former owner gets 404", s.call("DELETE", f"/v1/~/work/{item}", w.eli).status == 404 and s.call("GET", f"/v1/~/work/{item}/content", w.eli).status == 404)
    r = s.call("POST", f"{jobs}/claim", w.second, port="transfer", Accept="application/json")
    check("6.2", "each claim makes a new item, and they are counted", r.json()["item"] != item and r.json()["claims"] == 2 and r.json()["message"] == sent[0], r)
    item = r.json()["item"]
    r = s.call("DELETE", f"/v1/~/work/{item}?fingerprint={fingerprint(data[1])}", w.second)
    check("6.2", "a fingerprint that is given when finishing is checked", r.status == 422, r)
    r = s.call("DELETE", f"/v1/~/work/{item}?fingerprint={fingerprint(data[0])}", w.second)
    check("6.2", "deleting the item finishes it", r.status == 204, r)
    check("6.2", "deleting is safe to repeat", s.call("DELETE", f"/v1/~/work/{item}", w.second).status == 204)
    r = s.call("POST", f"{jobs}/messages/{sent[0]}/requeue", w.boss)
    check("6.2", "finished work can be queued again, by whoever manages the channel as well", r.status == 204 and s.ids(jobs, w.eli) == sent, r)
    r = claim(w.eli, "?worker=a%20b")
    check("openapi", "the name of a worker has to be a name", 400 <= r.status < 500, r)

    # An account that stops being a subscriber
    item = claim(w.second).lines()[0][0]
    s.change(jobs, accounts=[w.eli])
    check("6.2", "whoever is no longer a subscriber cannot fetch what it had claimed", s.call("GET", f"/v1/~/work/{item}/content", w.second).status in (403, 404))
    r = s.call("DELETE", f"/v1/~/work/{item}", w.second)
    check("6.2", "but it can still finish it", r.status == 204, r)
    # A queue that stops being one
    item = claim(w.eli).lines()[0][0]
    r = s.change(jobs, queue=False)
    check("6.2", "a queue can become an ordinary subscription", r.status == 200, r)
    check("6.2", "work that is claimed stays claimed", s.call("GET", f"/v1/~/work/{item}/content", w.eli).status == 200)
    check("6.2", "claiming from what is no queue gets 409", claim(w.eli).status == 409)

    # Many workers at once
    n = w.name()
    s.channel(n, [("source", w.maker)])
    jobs = s.subscription(n, "jobs", w.eli, w.second, queue=True)
    sent = {s.send(w.maker, fresh(), n) for _ in range(12)}
    with concurrent.futures.ThreadPoolExecutor(10) as pool:
        replies = list(pool.map(lambda i: claim((w.eli, w.second)[i % 2], f"?worker=w{i}"), range(30)))
    won = [r.lines()[0][2] for r in replies if r.status == 200]
    check("6.2", "exactly one worker gets each message, however many try at once", sorted(won) == sorted(sent) and sum(r.status == 204 for r in replies) == 18, (len(won), len(set(won)), [r.status for r in replies]))
    with concurrent.futures.ThreadPoolExecutor(1) as pool:
        start = time.monotonic()
        held = pool.submit(claim, w.eli, "?wait=20")
        time.sleep(1)
        message = s.send(w.maker, fresh(), n)
        r = held.result()
        check("6.2", "a claim can wait for work", r.status == 200 and r.lines()[0][2] == message and time.monotonic() - start < 5, r)


@test
def errors(s, w, check):
    r = s.call("GET", f"/v1/{w.a}/nothing", Accept="application/json")
    check("6.4", "what does not exist gets 404", r.status == 404, r)
    check("openapi", "an error as JSON has a code and a message", r.json().get("code") and r.json().get("message"), r)
    r = s.call("GET", f"/v1/{w.a}/nothing/subscriptions/x/messages", w.eli, port="transfer")
    check("6.1", "an error is plain text by default", r.status == 404 and r.kind() == "text/plain" and r.text.strip(), r)
    for body in "{", "[]", '"x"', "null", "":
        r = s.call("POST", "/v1/-/groups", body=body, Content_Type="application/json")
        check("6.4", f"a body of {body!r} is malformed, and gets 400 or 422", r.status in (400, 422), r)
    for q in "limit=0", "limit=1001", "limit=x":
        r = s.call("GET", f"/v1/-/groups?{q}")
        check("openapi", f"a page with {q} is refused with 400", r.status == 400, r)


@test
def pages(s, w, check):
    group = f"t{RUN}p"
    s.make("/v1/-/groups", {"name": group})
    names = sorted(f"n{i}" for i in range(7))
    for n in names:
        s.make(f"/v1/{group}/-/channels", {"name": n, "purpose": "p", "team": "t"})
    got, after, rounds = [], "", 0
    while after is not None and rounds < 10:
        r = s.call("GET", f"/v1/{group}/-/channels?limit=3" + (f"&after={urllib.parse.quote(after)}" if after else "")).json()
        got, after, rounds = got + [c["name"] for c in r["items"]], r["next"], rounds + 1
    check("openapi", "a list comes in pages, by name, with nothing twice or left out", got == names and rounds == 3, (got, rounds))


@test
def changes(s, w, check):
    n, sink = w.flow()
    for path in f"/v1/{n}", sink, f"/v1/{n}/publishers/source", f"/v1/{w.a}/-", f"/v1/{w.a}/-/accounts/nobody":
        r = s.call("GET", path)
        tag = r.headers["ETag"]
        r = s.call("PATCH", path, body={"title": "One"})
        check("openapi", "a change without If-Match gets 428", r.status == 428, r)
        r = s.call("PATCH", path, body={"title": "One"}, If_Match=tag)
        check("openapi", "a change with the right ETag gets 200, and changes only that", r.status == 200 and r.json()["title"] == "One", r)
        r2 = s.call("PATCH", path, body={"title": "Two"}, If_Match=tag)
        check("openapi", "a change with an old ETag gets 412", r2.status == 412, r2)
        check("openapi", "a change gives the new ETag", r.headers["ETag"] == s.call("GET", path).headers["ETag"] != tag, (tag, r.headers["ETag"]))
        r = s.call("PATCH", path, body={"nonsense": 1}, If_Match=r.headers["ETag"])
        check("openapi", "a field that does not exist is refused with 422", r.status == 422, r)
    s.change(f"/v1/{n}", contact="Kim")
    r = s.change(f"/v1/{n}", contact=None)
    check("openapi", "null takes a field away, as in a merge patch", r.status == 200 and not r.json().get("contact"), r)
    r = s.change(f"/v1/{n}", purpose=None)
    check("3.1", "a purpose cannot be taken away", r.status == 422, r)


@test
def utilities(s, w, check):
    get = lambda path, who=w.nobody, **h: s.call("GET", f"/v1/-/util/{path}", who, port="transfer", **h)
    r = get("time", None)
    check("6.6", "`time` needs no identity", r.status == 200 and abs(int(r.text) - time.time()) < 300, r)
    r = get("source", None)
    check("6.6", "`source` needs no identity", r.status == 200 and r.text.strip(), r)
    check("11", "strangers are not told the version", get("version", None).status == 401)
    check("6.6", "`version` says which this is", get("version").text.strip())
    check("6.6", "`address` says where to transfer files", re.fullmatch(r"https?://[^/]+\n?", get("address").text), get("address"))
    policy = dict(x for x in get("policy").lines() if len(x) == 2)
    check("6.6", "`policy` has one setting on each line", {"fingerprint_algorithms", "max_file_bytes", "staging_days", "staging_quota_bytes", "max_wait_seconds"} <= set(policy), policy)
    check("6.6", "`policy/{key}` is one bare value", get("policy/fingerprint_algorithms").text.splitlines()[0] == "sha256" and get("policy/max_wait_seconds").text.strip() == "60")
    check("6.4", "a policy that does not exist gets 404", get("policy/nothing").status == 404)
    named = lambda t: get("filename?" + urllib.parse.urlencode({"text": t})).text.rstrip("\n")
    check("6.6", "`filename` has the example of the specification", named("Q3 report (final).csv") == "Q3_report_final.csv", named("Q3 report (final).csv"))
    for t in "ok-1.txt", "../../etc/passwd", "-rf", ".hidden", "x" * 900, "報告", "a\tb\nc", "~", "é.txt":
        got = named(t)
        check("6.6", f"`filename` makes an acceptable name of {t[:20]!r}", NAME.fullmatch(got), got)
    for bad in "filename", "filename?text=", "filename?text=" + "x" * 1001:
        check("openapi", f"`{bad[:20]}` gets 422", get(bad).status == 422, get(bad))
    check("6.6", "`filename` leaves an acceptable name as it was", named("ok-1.txt") == "ok-1.txt")
    n, _ = w.flow()
    r = get(f"preview?channel={n}&name=a.txt", w.maker)
    check("6.6", "`preview` gives the final name", r.status == 200 and r.text.strip() == "a.txt", r)
    r = get(f"preview?channel={n}&name=a.txt", w.nobody)
    check("openapi", "`preview` is for whoever publishes to the channel", r.status == 403, r)


# Section 7: identity

@test
def secrets_of_accounts(s, w, check):
    who = s.account(f"{w.a}/keys{w.count}")
    secret = s.identity[who][1]
    check("7.1", "a secret begins with panama_", secret.startswith("panama_") and len(secret) > 30, secret[:10])
    me = lambda **h: s.call("GET", "/v1/~", None, **h)
    use = lambda user, password: me(Authorization="Basic " + base64.b64encode(f"{user}:{password}".encode()).decode())
    r = me()
    check("6.4", "nobody gets 401", r.status == 401 and r.headers.get("WWW-Authenticate"), r)
    r = s.call("GET", "/v1/~", who).json()
    check("openapi", "/v1/~ says who the caller is, and how that was proved", (r["account"], r["method"], r["administrator"]) == (who, "basic", False), r)
    wrong, unknown = use(who, "panama_wrong"), use(f"{w.a}/nobody-at-all", secret)
    check("7.1", "a wrong secret and an unknown account look the same", wrong.status == unknown.status == 401 and wrong.text == unknown.text, (wrong, unknown))
    second = s.make("/v1/~/credentials", {"type": "secret", "title": "Second"}, who)
    check("7.4", "an account can have several secrets at once", use(who, second["secret"]).status == 200 and use(who, secret).status == 200)
    listed = s.call("GET", "/v1/~/credentials", who)
    check("7.1", "a secret is shown only once", second["secret"] not in listed.text and secret not in listed.text and {c["title"] for c in listed.json()} == {"test", "Second"}, listed)
    r = s.call("DELETE", f"/v1/~/credentials/{second['id']}", who)
    check("7.4", "a secret can be revoked at once, without the other", r.status == 204 and use(who, second["secret"]).status == 401 and use(who, secret).status == 200, r)
    theirs = f"/v1/{w.a}/-/accounts/{who.split('/')[1]}/credentials"
    third = s.make(theirs, {"type": "secret", "title": "Third"})
    check("7.4", "an administrator sees the credentials of an account, without secrets", "Third" in [c["title"] for c in s.call("GET", theirs).json()] and third["secret"] not in s.call("GET", theirs).text)
    r = s.call("DELETE", f"{theirs}/{third['id']}")
    check("7.4", "an administrator can revoke one", r.status == 204 and use(who, third["secret"]).status == 401, r)
    r = s.call("POST", theirs, w.boss, {"type": "secret", "title": "x"})
    check("9.2", "a channel manager cannot issue credentials", r.status == 403, r)
    path = f"/v1/{w.a}/-/accounts/{who.split('/')[1]}"
    s.change(path, disabled=True)
    check("7.1", "a disabled account is refused at once", use(who, secret).status == 401, use(who, secret))
    s.change(path, disabled=False)
    check("7.1", "and works again once it is enabled", use(who, secret).status == 200)

    # Requests that other web sites make
    for h in {"Origin": "https://evil.example"}, {"Sec_Fetch_Site": "cross-site"}:
        r = s.call("POST", f"/v1/{w.a}/-/channels", "admin", {"name": f"evil{w.count}", "purpose": "p", "team": "t"}, **h)
        check("9.3", f"a change that comes from another web site ({list(h)[0]}) is refused", r.status == 403, r)
        check("9.3", "that is so on the transfer port too", s.call("POST", "/v1/~/credentials", who, {"type": "secret", "title": "x"}, port="transfer", **h).status == 403)


@test
def stated_identity(s, w, check):
    here = s.call("GET", "/v1/-/util/source", None, port="transfer").text.strip()
    if " via " in here:
        print("  not tested, because there is a proxy on the way: 7.1, stated identity")
        return
    n, sink = w.flow()
    who = s.account(f"{w.a}/stated{w.count}")
    s.change(sink, accounts=[w.eli, who])
    message = s.send(w.maker, data := fresh(), n)
    path = f"/v1/{w.a}/-/accounts/{who.split('/')[1]}"
    ask = lambda name=who, **h: s.call("GET", f"{sink}/messages", None, port="transfer", Panama_Account=name, **h)
    none = ask()
    check("7.1", "an account without a list needs proof", none.status == 401, none)
    unknown = ask(f"{w.a}/not-there")
    check("7.1", "a refusal does not say whether there is such an account", unknown.status == 401 and unknown.text.replace("not-there", who.split("/")[1]) == none.text, (unknown, none))
    r = s.change(path, believed_from=["192.0.2.1"])
    check("7.1", "an account is not believed from elsewhere", ask().status == 401 and here in ask().text, ask())
    for entry in here, f"{here}-{here}", here + ("/32" if "." in here else "/128"), "192.0.2.1":
        r = s.change(path, believed_from=["192.0.2.7", entry])
        good = entry != "192.0.2.1"
        check("7.1", f"an account with {entry!r} is {'' if good else 'not '}believed from {here}", r.status == 200 and (ask().status == 200) == good, (r, ask()))
    s.change(path, believed_from=[here])
    r = s.call("GET", "/v1/~", None, Panama_Account=who).json()
    check("openapi", "/v1/~ says that the identity was stated", r.get("method") == "stated" and r.get("account") == who, r)
    r = s.call("POST", f"{sink}/messages/{message}/ack?fingerprint={fingerprint(data)}", None, port="transfer", Panama_Account=who)
    check("7.1", "whoever is believed can do what the account can", r.status == 200, r)
    for h in "Accept_Language", "Origin", "Sec_Fetch_Site":
        for value in "same-origin", "":
            r = ask(**{h: value})
            check("7.1", f"a request with {h.replace('_', '-')} comes from a browser, and is not believed", r.status in (401, 403), r)
    r = ask(X_Forwarded_For="192.0.2.9")
    check("7.1", "an address alone does not match a request that came through a proxy", r.status == 401, r)
    s.change(path, believed_from=[f"192.0.2.9 via {here}"])
    check("7.1", "`via` matches what the proxy passes on, and only the last address counts", ask(X_Forwarded_For="10.9.9.9, 192.0.2.9").status == 200 and ask(X_Forwarded_For="192.0.2.9, 10.9.9.9").status == 401 and ask().status == 401)
    r = s.call("GET", "/v1/-/util/source", None, X_Forwarded_For="10.9.9.9, 192.0.2.9")
    check("7.1", "`source` says so in the same form", r.text.strip() == f"192.0.2.9 via {here}", r)
    s.change(path, believed_from=[here])
    r = s.call("POST", "/v1/~/credentials", None, {"type": "secret", "title": "x"}, Panama_Account=who)
    check("7.1", "a stated identity cannot make secrets", r.status == 403, r)
    credential = s.call("GET", "/v1/~/credentials", who).json()[0]["id"]
    r = s.call("DELETE", f"/v1/~/credentials/{credential}", None, Panama_Account=who)
    check("7.1", "a stated identity cannot revoke secrets", r.status == 403, r)
    r = s.call("GET", "/v1/~", w.eli, Panama_Account=who)
    check("7.1", "if a request has proof as well, both must be for the same account", r.status == 401, r)
    s.call("POST", "/v1/-/administrators", body={"account": who})
    check("7.1", "an administrator is never believed", ask().status == 401)
    s.call("DELETE", f"/v1/-/administrators/{who}")
    r = s.call("POST", f"/v1/{w.a}/-/accounts", body={"name": f"p{w.count}", "kind": "person", "believed_from": [here]})
    check("7.1", "a person cannot be believed", r.status == 422, r)
    for bad in "10.0.0.256", "10.0.0.0/33", "10.0.0.9-10.0.0.1", "somewhere", "0.0.0.0/0":
        r = s.change(path, believed_from=[bad])
        check("7.1", f"{bad!r} cannot be believed, and gets 422", r.status == 422, r)


@test
def sessions(s, w, check):
    who = f"{w.a}/pat{w.count}"
    s.make(f"/v1/{w.a}/-/accounts", {"name": who.split("/")[1], "kind": "person"})
    path = f"/v1/{w.a}/-/accounts/{who.split('/')[1]}"
    r = s.call("POST", f"{path}/password")
    temporary = r.json()["password"]
    days = (when(r.json()["expires"]).timestamp() - time.time()) / 86400
    check("7.1", "a temporary password lasts 7 days", 6.9 < days < 7.1, days)
    r = s.call("POST", f"/v1/{w.a}/-/accounts/eli/password")
    check("7.1", "only a person can have a password", r.status == 409, r)
    at = s.ports["management"]
    ours = f"{at.scheme}://{at.netloc}"

    def sign_in(password, account=who, port="management"):
        r = s.call("POST", "/v1/~/session", None, {"account": account, "password": password}, port=port, Origin=ours)
        cookie = r.headers.get("Set-Cookie") or ""
        return r, cookie, {"Cookie": cookie.split(";")[0], "Origin": ours}

    r, cookie, session = sign_in(temporary)
    check("7.1", "a person can sign in with it", r.status == 201 and r.json()["password_change_required"] is True, r)
    check("7.1", "the cookie cannot be read by scripts, nor sent by other sites", "httponly" in cookie.lower() and re.search(r"samesite=(strict|lax)", cookie.lower()), cookie.split(";")[1:])
    check("7.1", "over HTTPS, the cookie is for HTTPS only", at.scheme == "http" or "secure" in cookie.lower())
    r = s.call("GET", "/v1/-/groups", None, **session)
    check("7.1", "a temporary password is good only for choosing another", r.status == 403, r)
    choose = lambda new, current=temporary, **h: s.call("PUT", "/v1/~/password", None, {"new": new, "current": current}, **(h or session))
    r = choose("elevenchars")
    check("7.1", "a password has at least 12 characters", r.status == 422, r)
    r = choose("some words that fit", "wrong")
    check("openapi", "with a session, the current password is needed", 400 <= r.status < 500, r)
    good = "twelve chars"
    r = choose(good)
    check("7.1", "there are no rules about capitals or digits", r.status == 204, r)
    check("7.1", "the temporary password is of no more use", sign_in(temporary)[0].status == 401)
    r, _, session = sign_in(good)
    check("7.1", "a person can sign in with the password that they chose", r.status == 201 and r.json()["method"] == "session" and not r.json()["password_change_required"], r)
    check("7.1", "a session proves who somebody is", s.call("GET", "/v1/-/groups", None, **session).status == 200)
    r = s.call("GET", "/v1/~", None, Authorization="Basic " + base64.b64encode(f"{who}:{good}".encode()).decode())
    check("7.1", "a person's own password is not accepted as a secret", r.status == 401, r)
    r = s.call("GET", "/v1/~", None, port="transfer", Cookie=session["Cookie"])
    check("7.1", "only the management port accepts sessions", r.status == 401, r)
    r = s.call("POST", "/v1/~/session", None, {"account": who, "password": good}, port="transfer")
    check("7.1", "one cannot sign in on the transfer port", r.status == 404, r)
    r = s.call("POST", "/v1/~/credentials", None, {"type": "secret", "title": "x"}, Cookie=session["Cookie"], Origin="http://evil.example")
    check("7.1", "a change made with a session must come from the UI's own address", r.status == 403, r)
    r = s.call("POST", "/v1/~/credentials", None, {"type": "secret", "title": "For a script"}, **session)
    check("7.1", "a person can make a secret for a script", r.status == 201, r)

    _, _, other = sign_in(good)
    r = choose("another twelve", good, **session)
    check("7.1", "changing a password ends all other sessions, and not this one", r.status == 204 and s.call("GET", "/v1/~", None, **other).status == 401 and s.call("GET", "/v1/~", None, **session).status == 200, r)
    r = s.call("DELETE", "/v1/~/session", None, **session)
    check("7.1", "signing out ends the session", r.status == 204 and s.call("GET", "/v1/~", None, **session).status == 401, r)
    _, _, session = sign_in("another twelve")
    s.change(path, disabled=True)
    check("7.1", "disabling an account ends its sessions", s.call("GET", "/v1/~", None, **session).status == 401)

    # Guessing, for an account of its own because it has to wait afterwards
    name = f"{w.a}/guessed{w.count}"
    s.make(f"/v1/{w.a}/-/accounts", {"name": name.split("/")[1], "kind": "person"})
    password = s.call("POST", f"/v1/{name.replace('/', '/-/accounts/')}/password").json()["password"]
    tries = [sign_in("wrong password", name)[0] for _ in range(5)]
    check("7.1", "the first 5 wrong passwords are only wrong", [r.status for r in tries] == [401] * 5, tries)
    r = sign_in(password, name)[0]
    check("7.1", "after that, further tries have to wait", r.status == 429 and int(r.headers.get("Retry-After") or 0) > 0, r)


@test
def certificates(s, w, check):
    who = s.account(f"{w.a}/cert{w.count}")
    path = f"/v1/{w.a}/-/accounts/{who.split('/')[1]}/credentials"
    if not shutil.which("openssl"):
        print("  not tested, because there is no openssl: 7.2")
        return
    with tempfile.TemporaryDirectory() as d:
        subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-subj", f"/O={w.a}/CN=x", "-days", "3", "-keyout", f"{d}/k", "-out", f"{d}/c"], check=True, capture_output=True)
        pem = pathlib.Path(d, "c").read_text()
    record = {"type": "certificate", "title": "Pinned", "certificate": pem}
    r = s.call("POST", "/v1/~/credentials", who, record)
    check("7.2", "only administrators can register certificates", r.status == 403, r)
    r = s.call("POST", path, body=record)
    check("7.2", "a certificate can be registered itself", r.status == 201 and "secret" not in r.json(), r)
    r = s.call("POST", f"/v1/{w.a}/-/accounts/eli/credentials", body=record)
    check("7.2", "a certificate can be registered only once", r.status == 409, r)
    for bad in {"certificate": "nonsense"}, {}, {"ca": "no-such-ca", "subject": "CN=x"}:
        r = s.call("POST", path, body={"type": "certificate", "title": "Bad", **bad})
        check("7.2", f"a certificate with {list(bad) or 'nothing'} that makes no sense is refused with 422", r.status == 422, r)


# Section 9: management

@test
def roles(s, w, check):
    n, sink = w.flow()
    group = f"t{RUN}m{w.count}"
    s.make("/v1/-/groups", {"name": group})
    c = {"name": "new", "purpose": "p", "team": "t"}
    r = s.call("POST", f"/v1/{group}/-/channels", w.boss, c)
    check("9.2", "a channel manager's authority stops at the edge of the group", r.status == 403, r)
    r = s.call("POST", f"/v1/{w.a}/-/channels", w.boss, {**c, "name": w.name("m").split("/")[1]})
    check("9.2", "a channel manager can create channels", r.status == 201, r)
    for who in w.nobody, w.maker, w.eli:
        r = s.call("POST", f"/v1/{w.a}/-/channels", who, {**c, "name": "refused"})
        check("9.2", "others cannot create channels", r.status == 403, r)
        r = s.change(f"/v1/{n}", who, title="x")
        check("9.2", "others cannot change channels", r.status == 403, r)
    r = s.call("POST", f"/v1/{w.a}/-/accounts", w.boss, {"name": "refused", "kind": "system"})
    check("9.2", "a channel manager cannot create accounts", r.status == 403, r)
    r = s.call("POST", f"/v1/{w.a}/-/roles", w.boss, {"account": w.nobody, "role": "channel_manager"})
    check("9.2", "a channel manager cannot make another", r.status == 403, r)
    r = s.call("POST", f"/v1/{w.a}/-/roles", body={"account": w.nobody, "role": "viewer"})
    check("9.2", "the viewer role cannot be granted", r.status == 422, r)
    r = s.call("POST", "/v1/-/groups", w.boss, {"name": "refused"})
    check("9.2", "only administrators create groups", r.status == 403, r)
    for path in f"/v1/{w.a}/-/accounts", f"/v1/{w.a}/-/roles", f"/v1/{w.a}/-/events", f"/v1/{w.a}/-/audit":
        check("9.2", f"a channel manager sees {path.split('/')[-1]}, and others do not", s.call("GET", path, w.boss).status == 200 and s.call("GET", path, w.nobody).status == 403)
    for path in "/v1/-/settings", "/v1/-/audit", "/v1/-/events", "/v1/-/administrators":
        check("9.2", f"only administrators see {path}", s.call("GET", path, w.boss).status == 403 and s.call("GET", path).status == 200)
    message = s.send(w.maker, fresh(), n)
    r = s.waiting(sink, w.boss)
    check("9.2", "managing a channel does not include collecting from it", r.status == 403, r)
    r = s.call("GET", f"/v1/{n}/messages/{message}/content", w.boss)
    check("9.2", "nor reading its files, which only an administrator can", r.status == 403 and s.call("GET", f"/v1/{n}/messages/{message}/content").status == 200, r)
    check("9.2", "everyone who can sign in sees every channel and relation", all(s.call("GET", p, w.stranger).status == 200 for p in (f"/v1/{n}", sink, f"/v1/{n}/publishers", f"/v1/{w.a}/-/channels")))
    held = {(x["role"], x["on"]) for x in s.call("GET", f"/v1/{w.a}/-/accounts/boss/roles").json()}
    check("openapi", "the roles of an account can be listed", ("channel_manager", w.a) in held, held)
    held = {(x["role"], x["on"]) for x in s.call("GET", "/v1/~", w.eli).json()["roles"]}
    check("9.2", "being a subscriber means having a record", ("subscriber", f"{n}/sink") in held, sorted(held)[:5])
    mine = s.call("GET", "/v1/~/subscriptions?limit=1000", w.eli).json()["items"]
    check("openapi", "an account can list its own subscriptions", any(x["channel"] == n and x["name"] == "sink" for x in mine) and all(w.eli in x["accounts"] for x in mine))

    # Taking a role away
    temporary = s.account(f"{w.a}/temp{w.count}")
    role = s.make(f"/v1/{w.a}/-/roles", {"account": temporary, "role": "channel_manager"})
    allowed = s.change(f"/v1/{n}", temporary, title="Mine").status
    r = s.call("DELETE", f"/v1/{w.a}/-/roles/{role['id']}")
    check("9.2", "permission is checked when each action happens", allowed == 200 and r.status == 204 and s.change(f"/v1/{n}", temporary, title="Not mine").status == 403, r)
    admins = s.call("GET", "/v1/-/administrators").json()
    if admins == [s.identity["admin"][0]]:
        r = s.call("DELETE", f"/v1/-/administrators/{admins[0]}")
        check("9.2", "the last administrator cannot be removed", r.status == 409, r)
        r = s.change(f"/v1/{admins[0].replace('/', '/-/accounts/')}", disabled=True)
        check("9.2", "the last administrator cannot be disabled", r.status == 409, r)
    r = s.call("POST", "/v1/-/administrators", body={"account": f"{w.a}/nobody-at-all"})
    check("openapi", "an account that does not exist cannot be an administrator", r.status == 422, r)


@test
def open_channels(s, w, check):
    n = w.name()
    s.channel(n, access="open")
    closed = w.name()
    s.channel(closed)
    ask = lambda ch, *accounts, name="self": s.call("POST", f"/v1/{ch}/subscriptions", w.nobody, {"name": name, "purpose": "p", "team": "t", "accounts": accounts})
    r = ask(closed, w.nobody)
    check("9.2", "on a managed channel, only a manager adds subscriptions", r.status == 403, r)
    for accounts in [w.eli], [w.nobody, w.eli], []:
        r = ask(n, *accounts)
        check("9.2", "on an open channel, one can sign up no other account", 400 <= r.status < 500, r)
    r = ask(n, w.nobody)
    check("9.2", "on an open channel, any account may subscribe itself", r.status == 201, r)
    r = s.change(f"/v1/{n}/subscriptions/self", w.nobody, team="x")
    check("9.2", "only a manager can change the record afterwards", r.status == 403, r)
    r = s.call("POST", f"/v1/{n}/publishers", w.nobody, {"name": "x", "purpose": "p", "team": "t", "accounts": [w.nobody]})
    check("9.2", "nobody can make themselves a publisher", r.status == 403, r)


@test
def events(s, w, check):
    place = s.call("GET", "/v1/-/events?after=latest").json()
    check("9.1", "`after=latest` starts from now", place["items"] == [] and place["next"], place)
    n, sink = w.flow(title="Before")
    data = fresh()
    message = s.send(w.maker, data, n)
    s.ids(sink, w.eli)
    s.ack(sink, w.eli, message, data)
    s.change(f"/v1/{n}", w.boss, title="After")
    new = s.call("GET", f"/v1/-/events?limit=1000&after={place['next']}").json()
    ours = [(e["type"], e["account"]) for e in new["items"] if e["subject"].startswith(n)]
    admin = s.identity["admin"][0]
    check("9.1", "everything that happens is an event, oldest first, and collecting is not", ours == [("channel.created", admin), ("publisher.created", admin), ("subscription.created", admin), ("message.published", w.maker), ("channel.changed", w.boss)], ours)
    in_group = s.call("GET", f"/v1/{w.a}/-/events?limit=1000&after={place['next']}", w.boss)
    if check("9.1", "a place in the feed can be used for one group as well", in_group.status == 200, in_group):
        check("9.1", "the feed of a group has the same", [e["id"] for e in in_group.json()["items"]] == [e["id"] for e in new["items"] if e["subject"].split("/")[0] == w.a])
    other = s.call("GET", f"/v1/{w.b}/-/events?limit=1000&after={place['next']}").json()["items"]
    check("9.1", "another group does not hear of it", not [e for e in other if e["subject"].startswith(w.a)], other)
    with concurrent.futures.ThreadPoolExecutor(1) as pool:
        start = time.monotonic()
        held = pool.submit(s.call, "GET", f"/v1/-/events?wait=20&after={new['next']}")
        time.sleep(1)
        s.call("POST", f"/v1/{n}/notes", w.nobody, {"text": "Hello"})
        r = held.result()
        check("9.1", "a reader can wait for more", time.monotonic() - start < 5 and [e["type"] for e in r.json()["items"]] == ["note.added"], r)
    entries = s.call("GET", f"/v1/{w.a}/-/audit?limit=20", w.boss).json()["items"]
    change = next((e for e in entries if e["type"] == "channel.changed" and e["subject"] == n), None)
    check("9.1", "the audit log has who changed what, and what was there before", change and change["account"] == w.boss and "Before" in json.dumps(change["data"]), change)
    check("9.1", "the audit log is newest first", [e["time"] for e in entries] == sorted((e["time"] for e in entries), reverse=True))
    s.call("GET", f"/v1/{n}/messages/{message}/content")
    newest = s.call("GET", "/v1/-/audit?limit=5").json()["items"]
    check("9.2", "an administrator who reads a file is in the audit log", any(e["account"] == admin and message in json.dumps(e) for e in newest), newest)


@test
def moving(s, w, check):
    n, sink = w.flow(naming={"template": "{seq}-{name}"})
    one, two = fresh(), fresh()
    first = s.send(w.maker, one, n)
    s.send(w.maker, two, n)
    s.ack(sink, w.eli, first, one)
    s.call("POST", f"/v1/{n}/notes", body={"text": "Remember this"})
    r = s.call("GET", f"/v1/{n}/dump", w.boss)
    check("9.5", "only an administrator can dump a channel", r.status == 403, r)
    r = s.call("GET", f"/v1/{n}/dump")
    dump = r.text
    r2 = s.call("POST", f"/v1/-/channels/restore?as={w.name('copy')}", body=dump, Content_Type="application/json")
    check("9.5", "a channel cannot be copied with its messages on the server that it is on", r2.status == 409, r2)
    # So make it look as if it came from another.
    for m in r.json()["messages"]:
        for old in {v for v in m.values() if isinstance(v, str) and dump.count(v) and re.fullmatch(r"[0-9a-z]{26}", v)}:
            dump = dump.replace(old, old[:-8] + secrets.token_hex(4))
    check("9.5", "a dump has no secrets", all(x[1] not in dump for x in s.identity.values()))
    copy = w.name("copy")
    r = s.call("POST", f"/v1/-/channels/restore?as={copy}&dry_run=true", body=dump, Content_Type="application/json")
    check("9.5", "with dry_run, it only says what it would do", r.status == 200 and s.call("GET", f"/v1/{copy}").status == 404, r)
    r = s.call("POST", "/v1/-/channels/restore", body=dump, Content_Type="application/json")
    check("9.5", "a channel that is there already is not overwritten", r.status == 409, r)
    r = s.call("POST", f"/v1/-/channels/restore?as={copy}", body=dump, Content_Type="application/json")
    check("9.5", "a channel can be restored under another name", r.status == 201 and r.json()["messages_owed"] == 1 and w.maker in r.json()["accounts_existing"], r)
    waiting = s.waiting(f"/v1/{copy}/subscriptions/sink", w.eli).lines()
    check("9.5", "it is owed what it was owed before", [x[1] for x in waiting] == [fingerprint(two)], waiting)
    check("9.5", "its notes came with it", any("Remember this" in x["text"] for x in s.call("GET", f"/v1/{copy}/notes").json()["items"]))
    r = s.publish(w.maker, fresh(), copy, name="x")
    check("2.3", "{seq} carries on when a channel moves", r.status == 201 and r.lines()[0][2] == "3-x", r)
    r = s.call("POST", f"/v1/-/channels/restore?as={copy}2", body=json.dumps({**json.loads(dump), "panama_channel_dump": 99}), Content_Type="application/json")
    check("openapi", "a dump of a version that it does not know is refused", r.status in (400, 422), r)

    # A file that did not come with it
    absent = fresh()
    changed = dump.replace(fingerprint(two), fingerprint(absent))
    for m in json.loads(dump)["messages"]:
        for old in {v for v in m.values() if isinstance(v, str) and re.fullmatch(r"[0-9a-z]{26}", v)}:
            changed = changed.replace(old, old[:-8] + secrets.token_hex(4))
    again = w.name("copy")
    r = s.call("POST", f"/v1/-/channels/restore?as={again}", body=changed, Content_Type="application/json")
    if check("9.5", "files that are owed and not there are counted", r.status == 201 and (r.json()["files_missing"], r.json()["bytes_missing"]) == (1, 100), r):
        x = s.waiting(f"/v1/{again}/subscriptions/sink", w.eli).lines()[0]
        content = f"/v1/{again}/subscriptions/sink/messages/{x[0]}/content"
        r = s.call("GET", content, w.eli)
        check("9.5", "a subscriber gets 503 for one", r.status == 503, r)
        r = s.call("PUT", f"/v1/{again}/messages/{x[0]}/content", body=one)
        check("openapi", "only the right file can be supplied", 400 <= r.status < 500, r)
        r = s.call("PUT", f"/v1/{again}/messages/{x[0]}/content", body=absent)
        check("9.5", "an administrator can supply it", r.status == 204 and s.call("GET", content, w.eli).body == absent, r)


@test
def metrics(s, w, check):
    n, sink = w.flow()
    s.send(w.maker, fresh(), n, name="secret-name.csv")
    r = s.call("GET", f"/v1/{w.a}/-/metrics", w.nobody)
    lines = r.text.splitlines()
    check("10", "a tenant can read the metrics of its group, in OpenMetrics form", r.status == 200 and lines and lines[-1] == "# EOF", r)
    samples = [x for x in lines if x and not x.startswith("#")]
    check("10", "every one has the label `group`", samples and all(f'group="{w.a}"' in x for x in samples), [x for x in samples if f'group="{w.a}"' not in x][:3])
    check("10", "names of files are never labels", "secret-name" not in r.text)
    short = n.split("/")[1]
    find = lambda name: [x for x in samples if x.startswith(name + "{") and f'channel="{short}"' in x or x.startswith(name + "{") and f'channel="{n}"' in x]
    check("10", "messages are counted", find("panama_messages_published_total") and find("panama_messages_published_total")[0].split(" ")[1] in ("1", "1.0"), find("panama_messages_published_total"))
    check("10", "what waits is counted", find("panama_subscription_pending_messages") and find("panama_subscription_pending_messages")[0].split(" ")[1] in ("1", "1.0"), find("panama_subscription_pending_messages"))
    check("10", "a time that does not exist yet is left out", not find("panama_subscription_last_ack_timestamp_seconds"), find("panama_subscription_last_ack_timestamp_seconds"))
    kinds = {x.split(" ")[2]: x.split(" ")[3] for x in lines if x.startswith("# TYPE")}
    check("10", "counters are called counters, and gauges gauges", kinds.get("panama_messages_published") == "counter" and kinds.get("panama_subscription_late") == "gauge", kinds)
    s.call("POST", f"{sink}/end", body={"reason": "x"})
    after = s.call("GET", f"/v1/{w.a}/-/metrics").text
    check("5.5", "a subscription that ended disappears from the metrics", not [x for x in after.splitlines() if f'"{short}"' in x and 'subscription="sink"' in x])


@test
def urgency(s, w, check):
    """What needs attention, and in which order."""
    n = w.name()
    s.channel(n, [("source", w.maker)], retention={"min_days": 1, "alert_after_days": 0.00001})
    sinks = [s.subscription(n, f"s{i}", w.eli) for i in range(3)]
    s.send(w.maker, fresh(), n)
    time.sleep(1.5)
    far = (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(days=1)).strftime("%Y-%m-%dT%H:%M:%SZ")
    s.call("POST", f"{sinks[0]}/silence", body={"until": far, "note": "x"})
    items = s.call("GET", f"/v1/-/attention?group={w.a}", w.nobody).json()["items"]
    check("9.1", "everybody can see what needs attention", items)
    silenced = [bool(i["silenced_until"]) for i in items]
    check("openapi", "whatever is silenced comes last", silenced == sorted(silenced) and any(silenced), silenced)
    check("openapi", "with a group, there is only what is in it", all(i.get("group") == w.a for i in items), {i.get("group") for i in items})
    check("openapi", "certificates are only for those who manage the group", not [i for i in items if i["kind"] in ("certificate_expiring", "files_damaged", "clock_jumped")])
    listed = s.call("GET", f"/v1/{n}/subscriptions").json()["items"]
    check("openapi", "subscriptions are listed by name", [x["name"] for x in listed] == ["s0", "s1", "s2"], [x["name"] for x in listed])


@test
def at_the_same_time(s, w, check):
    n, _ = w.flow()
    tag = s.call("GET", f"/v1/{n}").headers["ETag"]
    with concurrent.futures.ThreadPoolExecutor(8) as pool:
        got = list(pool.map(lambda i: s.call("PATCH", f"/v1/{n}", body={"title": f"T{i}"}, If_Match=tag).status, range(8)))
        check("openapi", "of several changes to one copy of a record, one succeeds", sorted(got) == [200] + [412] * 7, got)
        name = w.name().split("/")[1]
        got = list(pool.map(lambda i: s.call("POST", f"/v1/{w.a}/-/channels", body={"name": name, "purpose": "p", "team": "t"}).status, range(8)))
        check("2.2", "of several that create the same name, one succeeds", sorted(got) == [201] + [409] * 7, got)
        n, sink = w.flow(naming={"template": "{seq}"})
        got = sorted(int(x.lines()[0][2]) for x in pool.map(lambda _: s.publish(w.maker, fresh(), n), range(24)))
        check("2.3", "{seq} has no gaps, however many publish at once", got == list(range(got[0], got[0] + 24)), got)
        # Two uploads of the same file: one takes over from the other, and it arrives whole.
        data = fresh(5_000_000)
        def upload(_):
            try:
                return s.stage(w.maker, data).status
            except OSError:
                return 409  # it lost, and the connection was closed before it had sent everything
        got = list(pool.map(upload, range(4)))
        path = f"/v1/~/staging/{fingerprint(data)}"
        # This client cannot wait for permission, so it asks first.
        if s.call("GET", path, w.maker).text.strip() != str(len(data)):
            s.stage(w.maker, data)
        r = s.call("PUT", path, w.maker, b"")
        check("4.2", "several uploads of one file at once leave it whole", r.status in (200, 201) and all(x in (200, 201, 409) for x in got), (got, r))
        message = s.call("POST", f"{path}/publish?channel={n}&name=x", w.maker).lines()[0][1]
        check("4.2", "and what is collected is right", s.call("GET", f"{sink}/messages/{message}/content", w.eli).body == data)


@test
def long_lists(s, w, check):
    n, sink = w.flow()
    data = fresh(10)
    with concurrent.futures.ThreadPoolExecutor(8) as pool:
        replies = list(pool.map(lambda i: s.publish(w.maker, data + str(i).encode(), n, name=f"f{i}"), range(1005)))
    check("4.1", "1,005 files can be published", all(r.status == 201 for r in replies), {r.status for r in replies})
    first = s.ids(sink, w.eli)
    rest = s.ids(sink, w.eli, f"?after={first[-1]}")
    check("6.1", "a list has at most 1,000, and `after` gets the rest", len(first) == 1000 and len(rest) == 5 and len({*first, *rest}) == 1005, (len(first), len(rest)))


@test
def defaults(s, w, check):
    if not s.restart:
        print("  not tested, because this server has settings of its own: the defaults")
        return
    got = s.call("GET", "/v1/-/settings").json()
    for section, name, want in (("4.1", "staging_days", 7), ("4.1", "staging_quota_bytes", None), ("4.5", "upload_shortcut", "group"), ("4.5", "integrity_scan_days", 30), ("4.6", "record_days", 400),
                                ("4.7", "clock_jump_hours", 24), ("4.7", "clock_wait_hours", 72), ("3.4", "review_months", 12), ("7.1", "trusted_networks", [])):
        check(section, f"{name} is {want} if nobody says", got.get(name, "missing") == want, got)


@test
def being_killed(s, w, check):
    if not s.restart:
        print("  not tested, because this server was running already: what survives being killed")
        return
    n, sink = w.flow()
    data, staged, partial = fresh(100_000), fresh(100_000), fresh(2_000_000)
    message = s.send(w.maker, data, n)
    done = s.send(w.maker, old := fresh(), n)
    s.ack(sink, w.eli, done, old)
    s.stage(w.maker, staged)
    path = f"/v1/~/staging/{fingerprint(partial)}"
    c = s.connect("transfer")
    c.putrequest("PUT", path)
    c.putheader("Authorization", s.basic(w.maker))
    c.putheader("Content-Length", str(len(partial)))
    c.endheaders()
    c.send(partial[:1_000_000])
    time.sleep(0.5)
    s.restart()
    c.close()
    check("4.1", "what was published is there after the server was killed", s.ids(sink, w.eli) == [message] and s.call("GET", f"{sink}/messages/{message}/content", w.eli).body == data)
    held = s.call("GET", f"/v1/~/staging/{fingerprint(staged)}", w.maker).text.strip()
    check("4.1", "what was staged is there", held == str(len(staged)), held)
    held = int(s.call("GET", path, w.maker).text)
    check("4.2", "a partial upload is there", 0 < held <= 1_000_000, held)
    r = s.call("PUT", path, w.maker, partial[held:], port="transfer", Content_Range=f"bytes {held}-{len(partial) - 1}/{len(partial)}")
    check("4.2", "and can be finished", r.status == 201, r)


def certificate(d, name, subject, by=None, purpose="clientAuth", start="20250101000000Z", end="20400101000000Z", extra=""):
    """Makes a key and a certificate, signed by another one or by itself."""
    d = pathlib.Path(d)
    ssl = lambda *a: subprocess.run(["openssl", *a], check=True, capture_output=True, cwd=d)
    ssl("req", "-new", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-subj", subject, "-keyout", f"{name}.key", "-out", f"{name}.csr")
    signer = by or name
    (d / "db").mkdir(exist_ok=True)
    (d / "db/index").write_text("")
    (d / "conf").write_text("[ca]\ndefault_ca=x\n[x]\ndatabase=db/index\nnew_certs_dir=db\nserial=db/serial\ndefault_md=sha256\npolicy=p\nunique_subject=no\nx509_extensions=e\n[p]\ncommonName=optional\norganizationName=optional\n[e]\n"
                            + ("basicConstraints=critical,CA:true\nkeyUsage=critical,keyCertSign,cRLSign\nsubjectKeyIdentifier=hash\n" if purpose == "ca" else f"extendedKeyUsage={purpose}\nsubjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid\n") + extra)
    signed = ["-selfsign", "-keyfile", f"{name}.key"] if not by else ["-cert", f"{by}.crt", "-keyfile", f"{by}.key"]
    ssl("ca", "-batch", "-notext", "-config", "conf", "-create_serial", "-preserveDN", "-startdate", start, "-enddate", end, *signed, "-in", f"{name}.csr", "-out", f"{name}.crt")
    return signer


@test
def https(s, w, check):
    if not s.restart or not shutil.which("openssl"):
        print("  not tested, because it needs a server of its own, and openssl: 7.2, HTTPS and client certificates")
        return
    with tempfile.TemporaryDirectory(prefix="panama-certificates-") as d:
        certificate(d, "ca", "/O=Test/CN=CA", purpose="ca")
        certificate(d, "ca2", "/O=Test/CN=Another CA", purpose="ca")
        certificate(d, "server", "/CN=localhost", "ca", "serverAuth", extra="subjectAltName=IP:127.0.0.1,DNS:localhost\n")
        subject = "/O=isp/CN=site1"
        certificate(d, "site1", subject, "ca")
        certificate(d, "renewed", subject, "ca")
        certificate(d, "expired", subject, "ca", end="20250601000000Z")
        certificate(d, "forged", subject, "ca2")
        certificate(d, "asserver", subject, "ca", "serverAuth")
        certificate(d, "pinned", "/CN=pinned")
        certificate(d, "impostor", "/CN=pinned")
        certificate(d, "dns", "/CN=other", "ca", extra="subjectAltName=DNS:site2.example\n")
        tls = f"certificate: {d}/server.crt, key: {d}/server.key"
        more = f"client_cas: [{{name: test, certificate: {d}/ca.crt}}]\n"
        with own_server(tls=tls, more=more) as server:
            at = Server(server.transfer, server.management, server.secret(), s.report, trust=f"{d}/ca.crt")
            group = "isp"
            at.make("/v1/-/groups", {"name": group})
            for a in "site1", "site2", "pinned", "keys":
                at.account(f"{group}/{a}")
            give = lambda account, **c: at.call("POST", f"/v1/{group}/-/accounts/{account}/credentials", body={"type": "certificate", "title": "x", **c})
            check("7.2", "a CA and a subject can be registered", give("site1", ca="test", subject="CN=site1,O=isp").status == 201)
            check("7.2", "a CA and a DNS name can be registered", give("site2", ca="test", dns_name="site2.example").status == 201)
            check("7.2", "a certificate can be registered itself", give("pinned", certificate=pathlib.Path(d, "pinned.crt").read_text()).status == 201)
            r = give("keys", ca="test", subject="CN=site1,O=isp")
            check("7.2", "a subject can be registered only once", r.status == 409, r)
            me = lambda cert, who=None: at.call("GET", "/v1/~", who, port="transfer", certificate=cert and (f"{d}/{cert}.crt", f"{d}/{cert}.key"))
            is_ = lambda r, account: r.status == 200 and r.json()["account"] == f"{group}/{account}" and r.json()["method"] == "certificate"
            check("7.2", "a certificate from a listed CA proves who somebody is", is_(me("site1"), "site1"), me("site1"))
            check("7.2", "so does one with the DNS name", is_(me("dns"), "site2"), me("dns"))
            check("7.2", "and one that is registered itself, even if it signed itself", is_(me("pinned"), "pinned"), me("pinned"))
            check("7.2", "a renewed one needs nothing, if the subject is the same", is_(me("renewed"), "site1"), me("renewed"))
            r = me("expired")
            check("7.2", "an expired one gets a 401 that names it and the date", r.status == 401 and "site1" in r.text and "2025" in r.text, r)
            check("7.2", "one from another CA is refused, whatever its subject", me("forged").status == 401, me("forged"))
            check("7.2", "one that is only for servers is refused", me("asserver").status == 401, me("asserver"))
            check("7.2", "another with the subject of a pinned one is refused", me("impostor").status == 401, me("impostor"))
            r = me("site1", f"{group}/keys")
            check("7.2", "if a request has both, the secret decides", r.status == 200 and r.json()["account"] == f"{group}/keys", r)
            listed = at.call("GET", f"/v1/{group}/-/accounts/site1/credentials").json()
            found = [c for c in listed if c["type"] == "certificate"]
            check("7.2", "it is on record when a certificate expires", found and (found[0].get("certificate_expires") or "").startswith("2040"), found)
            at.call("DELETE", f"/v1/{group}/-/accounts/site1/credentials/{found[0]['id']}")
            check("7.2", "revoking takes effect on the next request", me("site1").status == 401)
            check("7.1", "secrets work over HTTPS", me(None, f"{group}/keys").status == 200)

            place = urllib.parse.urlsplit(server.transfer)
            def shake(**limits):
                c = ssl.create_default_context(cafile=f"{d}/ca.crt")
                for k, v in limits.items():
                    c.set_alpn_protocols(v) if k == "alpn" else setattr(c, k, v)
                with socket.create_connection((place.hostname, place.port), 5) as raw, c.wrap_socket(raw, server_hostname="127.0.0.1") as t:
                    return t.version(), t.selected_alpn_protocol()
            check("7.2", "only HTTP/1.1 is offered", shake(alpn=["h2", "http/1.1"])[1] in ("http/1.1", None), shake(alpn=["h2", "http/1.1"]))
            check("7.2", "TLS 1.2 is accepted", shake(maximum_version=ssl.TLSVersion.TLSv1_2)[0] == "TLSv1.2")
            try:
                old = shake(minimum_version=ssl.TLSVersion.TLSv1, maximum_version=ssl.TLSVersion.TLSv1_1)
            except (ssl.SSLError, OSError, ValueError):
                old = None
            check("7.2", "nothing older is", old is None, old)

            at.make(f"/v1/{group}/-/accounts", {"name": "pat", "kind": "person"})
            password = at.call("POST", f"/v1/{group}/-/accounts/pat/password").json()["password"]
            r = at.call("POST", "/v1/~/session", None, {"account": f"{group}/pat", "password": password}, Origin=server.management)
            cookie = r.headers.get("Set-Cookie") or ""
            check("7.1", "over HTTPS, the cookie is for HTTPS only, and for this host only", cookie.startswith("__Host-panama_session=") and "secure" in cookie.lower(), cookie.split(";")[1:])


@test
def networks(s, w, check):
    """A machine of its own is trusted, whichever of its addresses is used."""
    if not s.restart:
        print("  not tested, because it needs a server of its own: 7.1, which networks are trusted")
        return
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as x:
        try:
            x.connect(("192.0.2.1", 9))  # sends nothing
            mine = x.getsockname()[0]
        except OSError:
            mine = "127.0.0.1"
    if mine.startswith("127."):
        print("  not tested, because this machine has no address but 127.0.0.1: 7.1, which networks are trusted")
        return
    for listed in False, True:
        with own_server(address="0.0.0.0", more=f"trusted_networks: [{mine}/32]\n" if listed else "") as server:
            at = Server(server.transfer.replace("127.0.0.1", mine), server.management, server.secret(), s.report)
            r = at.call("GET", "/v1/~", port="transfer")
            if listed:
                check("7.1", "a secret is accepted over plain HTTP from a network that is listed", r.status == 200, r)
            else:
                check("7.1", "the server's own machine is always trusted with secrets, by any of its addresses", r.status == 200, r)


@test
def everything_was_called(s, w, check):
    """Has to be the last."""
    never = {"/v1/-/clock/accept"}  # that needs a clock that has jumped
    missing = [f"{m} {p}" for m, p, _ in s.description.operations() if p not in never and not {x for x in s.description.seen[m, p] if x < 400}]
    check("openapi", "every operation that is described was made to succeed", not missing, missing)


# Running it

class Own:
    """A new server, in a directory that is deleted afterwards."""

    def __init__(self, folder, address, tls, more):
        self.dir, self.process = folder, None
        self.ports = []
        for _ in range(2):
            with socket.create_server(("127.0.0.1", 0)) as x:
                self.ports.append(x.getsockname()[1])
        self.transfer, self.management = (f"http{'s' if tls else ''}://127.0.0.1:{p}" for p in self.ports)
        self.panama("init", "--data", "data", "--admin", "it/admin", "--output", "admin.curlrc")
        tls = f", {tls}" if tls else ""
        (folder / "data/panama.yaml").write_text(f'transfer: {{listen: "{address}:{self.ports[0]}"{tls}}}\nmanagement: {{listen: "127.0.0.1:{self.ports[1]}"{tls}}}\nmetrics: {{listen: ""}}\nfree_space_floor_percent: 1\n{more}')

    def panama(self, *args):
        subprocess.run([Own.program, *args], cwd=self.dir, check=True, capture_output=True)

    def secret(self):
        return admin_of(self.dir / "admin.curlrc")

    def start(self):
        with open(self.dir / "log", "a") as log:
            self.process = subprocess.Popen([Own.program, "serve", "--data", "data"], cwd=self.dir, stderr=log)
        for port in self.ports:
            for _ in range(100):
                with contextlib.suppress(OSError), socket.create_connection(("127.0.0.1", port), 1):
                    break
                time.sleep(0.1)
            else:
                sys.exit(f"the server did not start: {(self.dir / 'log').read_text()}")

    def restart(self):
        self.process.kill()
        self.process.wait()
        self.start()


@contextlib.contextmanager
def own_server(address="127.0.0.1", tls="", more=""):
    with tempfile.TemporaryDirectory(prefix="panama-conformance-") as d:
        server = Own(pathlib.Path(d), address, tls, more)
        server.start()
        try:
            yield server
            for line in (server.dir / "log").read_text().splitlines():
                if "level=ERROR" in line or "panic" in line:
                    print("  the server's log:", line[:300])
        finally:
            server.process.terminate()
            server.process.wait()


def admin_of(file):
    m = re.search(r'^\s*user\s*=\s*"?([^":\s]+):([^"\s]+)', pathlib.Path(file).read_text(), re.M)
    return m[1], m[2]


def run(transfer, management, admin, only, restart=None):
    report = Report()
    s = Server(transfer, management, admin, report, restart)
    w = World(s)
    for f in TESTS:
        if only and f.__name__ not in only:
            continue
        before = len(report.differences)
        try:
            f(s, w, report.check)
        except Exception as e:  # one that cannot go on must not hide the others
            where = traceback.extract_tb(e.__traceback__)
            line = next((x for x in reversed(where) if x.name == f.__name__), where[-1])
            report.check("?", f"{f.__name__} could not go on, at line {line.lineno}: {type(e).__name__} {e}", False)
        print("ok:" if len(report.differences) == before else "NOT ok:", f.__name__.replace("_", " "), flush=True)
    print(f"\n{report.checks} comparisons, {len(report.differences)} differences")
    for d in report.differences:
        print(" -", d)
    return not report.differences


def main():
    p = argparse.ArgumentParser(description="Compares a running server with the specification. Never use one that matters.")
    p.add_argument("--transfer", help="address of the transfer port")
    p.add_argument("--management", help="address of the management port")
    p.add_argument("--admin", help="file for curl with an administrator's secret")
    p.add_argument("tests", nargs="*", help="only these tests")
    a = p.parse_args()
    given = [a.transfer, a.management, a.admin]
    if all(given):
        sys.exit(not run(a.transfer, a.management, admin_of(a.admin), a.tests))
    if any(given):
        p.error("give --transfer, --management and --admin, or none of them")
    with tempfile.TemporaryDirectory(prefix="panama-program-") as d:
        Own.program = f"{d}/panama"
        subprocess.run(["go", "build", "-o", Own.program, "./cmd/panama"], cwd=ROOT, check=True)
        with own_server() as server:
            good = run(server.transfer, server.management, server.secret(), a.tests, server.restart)
    sys.exit(not good)


if __name__ == "__main__":
    main()
