#!/usr/bin/env python3
"""Tests the browser UI, with a real server and a real browser.

It needs Go, Python with Playwright (pip install playwright), and Chrome or
Chromium. CHROME says where that is, if Playwright has none of its own.

    python3 test/browser.py
"""
import contextlib
import json
import os
import pathlib
import re
import socket
import subprocess
import tempfile
import time
import urllib.request

from playwright.sync_api import expect, sync_playwright

ROOT = pathlib.Path(__file__).resolve().parent.parent
NASTY = "<img src=x onerror=alert(1)><script>alert(2)</script>"
CONTENTS = """
groups:
  isp:
    title: ISP Operations
    accounts:
      site: {kind: system}
      bob: {kind: person}
      carol: {kind: person}
    channels:
      logs:
        title: "%(nasty)s"
        purpose: "Daily logs %(nasty)s"
        team: ISP Operations
        retention: {min_days: 30, alert_after_days: 0.00001}
        publishers:
          sites: {purpose: Logs, team: ISP Operations, accounts: [isp/site], expected_gap_hours: 1000}
          silent: {purpose: Logs, team: Facilities, accounts: [isp/site], expected_gap_hours: 0.0001}
        subscriptions:
          billing: {purpose: Invoices, team: Billing, contact: "Dana %(nasty)s", depends: The invoice run, accounts: [isp/carol]}
          capacity: {purpose: Forecasts, team: Planning, accounts: [isp/carol], review_by: 2026-01-01}
      quiet: {purpose: Nothing much, team: ISP Operations, stage: deprecated, notice: Use isp/logs}
""" % {"nasty": NASTY}


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Server:
    def __init__(self, folder):
        self.folder = pathlib.Path(folder)
        self.transfer, self.management = free_port(), free_port()
        self.url = f"http://127.0.0.1:{self.management}/"
        subprocess.run(["go", "build", "-o", self.folder / "panama", "./cmd/panama"], cwd=ROOT, check=True)
        self.run("init", "--data", "data", "--admin", "it/alice", "--output", "alice.curlrc")
        (self.folder / "data/panama.yaml").write_text(
            f'transfer: {{listen: "127.0.0.1:{self.transfer}"}}\nmanagement: {{listen: "127.0.0.1:{self.management}"}}\nmetrics: {{listen: ""}}\nfree_space_floor_percent: 0\n')
        self.log = open(self.folder / "log", "w")
        self.process = subprocess.Popen([self.folder / "panama", "serve", "--data", "data"], cwd=folder, stderr=self.log, stdout=self.log)
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        for _ in range(100):
            with contextlib.suppress(OSError):
                self.opener.open(self.url)
                break
            time.sleep(0.1)
        (self.folder / "contents.yaml").write_text(CONTENTS)
        self.manage("apply", "contents.yaml")
        self.manage("secret", "isp/site", "--output", "site.curlrc")

    def run(self, *args):
        return subprocess.run([self.folder / "panama", *args], cwd=self.folder, check=True, capture_output=True, text=True).stdout

    def manage(self, command, *args):
        env = ["--server", self.url.rstrip("/"), "--as", "alice.curlrc"]
        return self.run(command, *env, *args)

    def send(self, name):
        (self.folder / name).write_text(name)
        env = dict(os.environ, PANAMA_URL=f"http://127.0.0.1:{self.transfer}", PANAMA_CURL=str(self.folder / "site.curlrc"), NO_PROXY="127.0.0.1", no_proxy="127.0.0.1")
        subprocess.run([ROOT / "client/panama.sh", "send", name, "isp/logs:sites"], cwd=self.folder, env=env, check=True, capture_output=True)

    def api(self, path):
        user = re.search(r'user = "(.*)"', (self.folder / "alice.curlrc").read_text())[1]
        import base64
        r = urllib.request.Request(self.url + path, headers={"Authorization": "Basic " + base64.b64encode(user.encode()).decode()})
        return json.load(self.opener.open(r))

    def stop(self):
        self.process.terminate()
        assert self.process.wait(20) == 0, "the server did not stop cleanly"
        self.log.close()


def ok(what):
    print("ok:", what, flush=True)


def new_page(browser, problems, **options):
    context = browser.new_context(viewport={"width": 1200, "height": 900}, **options)
    page = context.new_page()
    page.set_default_timeout(10_000)
    page.on("pageerror", lambda e: problems.append(str(e)))
    # A refusal is not a fault of the page, though Chrome logs it as one.
    page.on("console", lambda m: problems.append(m.text) if m.type in ("error", "warning") and "Failed to load resource" not in m.text else None)
    page.on("dialog", lambda d: (problems.append(f"it ran a script: {d.message}"), d.dismiss()))
    return page


def sign_in(page, account, password):
    page.get_by_label("Account").fill(account)
    page.get_by_label("Password", exact=True).fill(password)
    page.get_by_role("button", name="Sign in").click()


def choose(page, current, new, again=None):
    page.get_by_label(re.compile("^(The temporary|Current) password")).fill(current)
    page.get_by_label("New password", exact=True).fill(new)
    page.get_by_label("New password again").fill(again or new)
    page.get_by_role("button", name="Set password").click()


def heading(page, text):
    expect(page.get_by_role("heading", level=1)).to_have_text(text)


def answer(page, title, button, **fields):
    box = page.locator("details", has=page.get_by_text(title, exact=True))
    box.locator("summary").click()
    for label, value in fields.items():
        box.get_by_label(label.replace("_", " ")).fill(value)
    box.get_by_role("button", name=button).click()


def test(server, browser):
    problems = []
    page = new_page(browser, problems)
    said = page.locator("#said")
    good = "correct horse battery"

    # Signing in for the first time.
    page.goto(server.url + "#/isp/logs/subscriptions/billing")
    heading(page, "Sign in to Panama")
    sign_in(page, "it/alice", "wrong")
    expect(page.get_by_role("alert")).to_have_text("Unknown account or wrong password.")
    temporary = server.manage("password", "it/alice").strip()
    sign_in(page, "it/alice", temporary)
    heading(page, "Choose a password")
    expect(page.locator("input[name=account]")).to_be_hidden()
    choose(page, temporary, good, "something else")
    expect(page.get_by_text("These two are not the same.")).to_be_visible()
    choose(page, temporary, "short")
    expect(page.get_by_text("at least 12 characters;")).to_be_visible()
    expect(page.get_by_label("New password", exact=True)).to_have_attribute("aria-invalid", "true")
    choose(page, "wrong", good)
    expect(page.get_by_text("That is not your password.")).to_be_visible()
    choose(page, temporary, good)
    heading(page, "billing")  # which is where the address led
    cookies = page.context.cookies()
    assert len(cookies) == 1 and cookies[0]["httpOnly"] and cookies[0]["sameSite"] == "Strict", cookies
    assert page.evaluate("document.cookie") == "", "scripts can read the cookie"
    ok("signing in with a temporary password")

    # What needs attention.
    server.send("one.log")
    server.send("two.log")
    time.sleep(1.5)  # by when they are late
    page.get_by_role("link", name="Attention").click()
    expect(page.get_by_role("heading", level=1)).to_have_text(re.compile("things need attention"))
    items = page.locator(".watch li")
    expect(items.filter(has_text="billing on isp/logs has 2 files waiting")).to_have_count(1)
    expect(items.filter(has_text="silent on isp/logs has never published anything")).to_have_count(1)
    expect(items.filter(has_text="time to ask whether capacity on isp/logs is still needed")).to_have_count(1)
    assert "onerror" in items.first.inner_text() or "onerror" in items.nth(1).inner_text(), "what is in the records should be shown as it is"
    ok("what needs attention")

    # Looking around.
    page.get_by_role("link", name="Channels").click()
    heading(page, "Channels")
    expect(page.locator("tr", has_text="quiet")).to_contain_text("deprecated")
    page.get_by_role("link", name="logs").click()
    heading(page, "isp/logs")
    expect(page.locator("tr", has_text="one.log")).to_contain_text("Collected by 0 of 2")
    expect(page.locator("tr", has_text="billing")).to_contain_text("Late")
    answer(page, "Add a note", "Add note", Note=f"First\nsecond {NASTY}")
    expect(said).to_have_text("The note was added.")
    expect(page.locator(".notes li").first).to_contain_text(f"it/alice")
    page.get_by_role("link", name="silent").click()
    heading(page, "silent")
    expect(page.get_by_text("Nothing has arrived for longer than expected.")).to_be_visible()
    expect(said).to_be_empty()
    page.go_back()
    heading(page, "isp/logs")
    ok("channels, publishers and notes")

    # Following up.
    page.get_by_role("link", name="billing").click()
    heading(page, "billing")
    expect(page.locator(".course li")).to_have_count(3)
    draft = page.locator(".draft").inner_text()
    assert "2 files are waiting" in draft and "The invoice run" in draft, draft
    page.context.grant_permissions(["clipboard-read", "clipboard-write"])
    page.get_by_role("button", name="Copy message").click()
    expect(said).to_have_text("Copied.")
    assert page.evaluate("navigator.clipboard.readText()") == draft
    answer(page, "It is broken, and will be fixed", "Silence alerts", What_is_wrong="")
    expect(page.get_by_text("Say why")).to_be_visible()
    page.get_by_label("What is wrong").fill("Dana is moving it to a new server")
    page.get_by_role("button", name="Silence alerts").click()
    expect(said).to_have_text("Alerts are silenced.")
    expect(page.locator(".notes")).to_contain_text("Dana is moving it")
    page.get_by_role("link", name="Attention").click()
    expect(page.get_by_role("heading", name="Silenced")).to_be_visible()
    page.go_back()
    answer(page, "It works again", "Turn alerts on", What_happened="It moved")
    expect(said).to_have_text("Alerts are on again.")
    answer(page, "We are asking the wrong people", "Change contact", Team="New Billing", Contact="Erin")
    expect(said).to_contain_text("The contact was changed.")
    expect(page.locator(".notes")).to_contain_text('team was "Billing"')
    assert server.api("v1/isp/logs/subscriptions/billing")["contact"] == "Erin"
    answer(page, "It is still needed", "Confirm that it is needed", Anything_to_add="Asked Erin")
    expect(said).to_have_text("Confirmed.")
    answer(page, "It is not needed any more", "End subscription", Why="Erin said so")
    expect(said).to_have_text("The subscription has ended.")
    expect(page.get_by_text("This subscription ended")).to_be_visible()
    expect(page.get_by_text("Record the answer")).to_have_count(0)
    assert server.api("v1/isp/logs/subscriptions/billing")["ended"]
    ok("following up, with every answer")

    # Two people change the same thing.
    page.goto(server.url + "#/isp/logs/subscriptions/capacity")
    heading(page, "capacity")
    other = page.context.new_page()
    other.goto(server.url + "#/isp/logs/subscriptions/capacity")
    heading(other, "capacity")
    answer(other, "We are asking the wrong people", "Change contact", Contact="First")
    expect(other.locator("#said")).to_contain_text("The contact was changed.")
    answer(page, "We are asking the wrong people", "Change contact", Contact="Second")
    expect(page.get_by_text("It has changed since you read it.")).to_be_visible()
    assert server.api("v1/isp/logs/subscriptions/capacity")["contact"] == "First"
    other.close()
    ok("an edit of something that somebody else changed")

    # Somebody who manages nothing, and somebody who collects.
    for name, may in ("bob", False), ("carol", True):
        theirs = new_page(browser, problems)
        theirs.goto(server.url)
        temporary = server.manage("password", f"isp/{name}").strip()
        sign_in(theirs, f"isp/{name}", temporary)
        choose(theirs, temporary, good + name)
        expect(theirs.get_by_role("heading", level=1)).to_contain_text("attention")
        theirs.goto(server.url + "#/isp/logs/subscriptions/capacity")
        heading(theirs, "capacity")
        expect(theirs.get_by_text("Add a note", exact=True)).to_be_visible()
        expect(theirs.get_by_text("It is not needed any more", exact=True)).to_have_count(1 if may else 0)
        expect(theirs.get_by_text("We are asking the wrong people", exact=True)).to_have_count(0)
        theirs.context.close()
    ok("those with other roles")

    # Changing a password, and what becomes of other sessions.
    elsewhere = new_page(browser, problems)
    elsewhere.goto(server.url)
    sign_in(elsewhere, "it/alice", good)
    expect(elsewhere.get_by_role("heading", level=1)).to_contain_text("attention")
    page.get_by_role("link", name="it/alice").click()
    heading(page, "it/alice")
    page.get_by_text("Change your password").click()
    choose(page, good, "another good password")
    expect(said).to_contain_text("Your password was changed.")
    elsewhere.get_by_role("link", name="Channels").click()
    heading(elsewhere, "Sign in to Panama")
    elsewhere.context.close()
    page.get_by_role("button", name="Sign out").click()
    heading(page, "Sign in to Panama")
    page.reload()
    heading(page, "Sign in to Panama")
    ok("changing a password, and signing out")

    # Too many wrong passwords.
    for _ in range(6):
        sign_in(page, "isp/bob", "wrong")
        expect(page.get_by_role("button", name="Sign in")).to_be_enabled()
    expect(page.get_by_role("alert")).to_contain_text("Too many wrong passwords")
    sign_in(page, "it/alice", "another good password")
    expect(page.get_by_role("heading", level=1)).to_contain_text("things need attention")
    page.goto(server.url + "#/no/such")
    heading(page, "That is not here")
    page.goto(server.url + "#/a/b/c/d/e")
    heading(page, "There is no such page")
    ok("things that go wrong")

    # By keyboard, on a phone, and in the dark.
    page.goto(server.url + "#/isp/logs")
    heading(page, "isp/logs")
    page.reload()
    heading(page, "isp/logs")
    page.keyboard.press("Tab")
    expect(page.locator(".skip")).to_be_focused()
    page.keyboard.press("Enter")
    expect(page.locator("main")).to_be_focused()
    assert page.url.endswith("#/isp/logs"), page.url
    for path in "#/", "#/-/channels", "#/isp/logs", "#/isp/logs/subscriptions/capacity", "#/~":
        page.set_viewport_size({"width": 360, "height": 740})
        page.goto(server.url + path)
        page.wait_for_function("document.querySelector('h1')")
        page.wait_for_timeout(200)
        wide = page.evaluate("document.documentElement.scrollWidth")
        assert wide <= 360, f"{path} is {wide} pixels wide on a phone"
    expect(page.locator(".warning")).to_have_count(0)
    page.goto(server.url.replace("127.0.0.1", "panama.test"))
    expect(page.locator(".warning")).to_contain_text("not encrypted")
    ok("keyboard, phone, and a connection that is not encrypted")

    assert not problems, problems
    log = (server.folder / "log").read_text()
    for secret in (good, "another good password", temporary, cookies[0]["value"]):
        assert secret not in log, "a secret was logged"
    assert "level=ERROR" not in log, log


def main():
    with tempfile.TemporaryDirectory(prefix="panama-ui-") as folder:
        server = Server(folder)
        try:
            with sync_playwright() as p:
                browser = p.chromium.launch(executable_path=os.environ.get("CHROME"), args=["--no-proxy-server", "--host-resolver-rules=MAP panama.test 127.0.0.1"] + (["--no-sandbox"] if os.geteuid() == 0 else []))
                test(server, browser)
                browser.close()
        finally:
            server.stop()


if __name__ == "__main__":
    main()
