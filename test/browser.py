#!/usr/bin/env python3
"""Tests the browser UI, with a real server and a real browser.

It needs Go, Python with Playwright (pip install playwright), and Chrome or
Chromium. CHROME says where that is, if Playwright has none of its own.

    python3 test/browser.py
"""
import hashlib
import os
import re
import subprocess
import tempfile
import time

from playwright.sync_api import expect, sync_playwright

from uiserver import NASTY, ROOT, Server, Wire, ok


def new_page(browser, problems, **options):
    context = browser.new_context(viewport={"width": 1200, "height": 900}, **options)
    page = context.new_page()
    page.set_default_timeout(10_000)
    page.on("pageerror", lambda e: problems.append(str(e)))
    # A refusal is not a fault of the page, though Chrome logs it as one.
    page.on("console", lambda m: problems.append(m.text) if m.type in ("error", "warning") and "Failed to load resource" not in m.text else None)
    page.on("dialog", lambda d: None if d.type == "beforeunload" else (problems.append(f"it ran a script: {d.message}"), d.dismiss()))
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


def expand(page, title):
    """Opens something that can be opened, and returns it."""
    box = page.locator("details", has=page.locator("summary", has_text=re.compile(f"^{re.escape(title)}$"))).last
    if box.get_attribute("open") is None:
        box.locator("summary").first.click()
    return box


def fill(box, **fields):
    for label, value in fields.items():
        label = label.replace("_", " ")
        input = box.get_by_label(label, exact=True)
        if input.count() == 0:
            input = box.get_by_label(re.compile(f"^{label}"))
        if input.evaluate("e => e.tagName") == "SELECT":
            input.select_option(value)
        else:
            input.fill(value)


def managing(server, browser, page, problems):
    said = page.locator("#said")
    base = server.url + "#"

    # Everything that one flow needs, from nothing, and then a file through it.
    page.goto(base + "/-/channels")
    box = expand(page, "Add a group")
    box.get_by_role("button", name="Create group").click()
    expect(box.get_by_label("Name", exact=True)).to_have_attribute("aria-invalid", "true")
    fill(box, Name="lab", Title="The laboratory")
    box.get_by_role("button", name="Create group").click()
    expect(said).to_have_text("lab was created.")
    heading(page, "lab")
    for name, kind in ("scope", "system"), ("reader", "system"), ("eve", "person"):
        box = expand(page, "Add an account")
        fill(box, Name=name, What_it_is=kind)
        box.get_by_role("button", name="Create account").click()
        heading(page, f"lab/{name}")
        expect(page.get_by_text("Nothing. No channel would notice if it went away.")).to_be_visible()
        page.get_by_role("link", name="lab", exact=True).click()
        heading(page, "lab")

    box = expand(page, "Add a channel")
    fill(box, Name="images", Team="Microscopy")
    fill(expand(page, "How long files are kept"), Keep_every_file="soon")
    expand(page, "How long files are kept").locator("summary").click()  # out of sight
    create = box.get_by_role("button", name="Create channel")
    create.click()
    expect(box.get_by_text("This must be a number, without any units.")).to_be_visible()
    fill(box, Keep_every_file="20", Delete_files_after="10")
    create.click()
    expect(box.get_by_text("This is required.")).to_be_visible()
    fill(box, What_it_is_for="Pictures of samples")
    create.click()
    expect(box.get_by_text("at least \u201cKeep every file for at least, in days\u201d, which is 20")).to_be_visible()
    fill(box, Delete_files_after="")
    fill(expand(page, "What files can be called, and how large they can be"), Names_must_match=r"[a-z]+\.png", Largest_file="0.5")
    create.click()
    heading(page, "lab/images")
    made = server.api("v1/lab/images")
    assert made["retention"] == {"min_days": 20, "max_days": None, "alert_after_days": None}, made
    assert made["max_file_bytes"] == 500_000 and made["naming"]["pattern"] == r"[a-z]+\.png" and made["access"] == "managed", made

    box = expand(page, "Add a publisher")
    fill(box, Name="microscope", What_it_sends="Pictures", Team="Microscopy", Longest_time="1.5")
    box.get_by_label("Accounts of lab").select_option("lab/scope")
    box.get_by_role("button", name="Add to the list").click()
    box.get_by_role("button", name="Add to the list").click()
    expect(box.get_by_label("Accounts that can publish")).to_have_value("lab/scope")
    box.get_by_role("button", name="Create publisher").click()
    heading(page, "microscope")
    page.get_by_role("link", name="lab/images").click()
    box = expand(page, "Add a subscription")
    fill(box, Name="analysis", What_it_is_for="Counting cells", Team="Biology", Accounts_that_can_collect="lab/reader, lab/nobody")
    box.get_by_role("button", name="Create subscription").click()
    expect(box.get_by_text(re.compile("lab/nobody"))).to_be_visible()
    fill(box, Accounts_that_can_collect="lab/reader")
    box.get_by_role("button", name="Create subscription").click()
    heading(page, "analysis")
    assert server.api("v1/lab/images/subscriptions/analysis")["review_by"], "a new subscription should have a review date"

    secrets = []
    for name in "scope", "reader":
        page.goto(base + f"/lab/-/accounts/{name}")
        heading(page, f"lab/{name}")
        box = expand(page, "Make a secret")
        fill(box, Title="The test")
        box.get_by_role("button", name="Make secret").click()
        shown = page.locator(".once .code")
        secrets.append(shown.inner_text())
        with page.expect_download() as download:
            page.get_by_role("button", name="Save as a file for curl").click()
        assert download.value.suggested_filename == f"lab-{name}.curlrc"
        download.value.save_as(server.folder / f"{name}.curlrc")
        page.get_by_role("button", name="I have it").click()
        expect(shown).to_have_count(0)
        assert secrets[-1] not in page.content(), "a secret stays on the page"
        expect(page.locator("tr", has_text="The test")).to_have_count(1)
    server.client("scope", "send", "cells.png", "lab/images:microscope")
    page.goto(base + "/lab/images")
    expect(page.locator("tr", has_text="cells.png")).to_contain_text("Collected by 0 of 1")
    assert "cells.png" in server.client("reader", "list", "lab/images/analysis")
    page.goto(base + "/lab/-/accounts/reader")
    expect(page.locator("main li")).to_have_text("Collects from lab/images as analysis")
    ok("setting up a flow from nothing, and sending a file through it")

    # Changing records: only what was changed, and nothing by accident.
    page.goto(base + "/lab/images")
    box = expand(page, "Change this channel")
    save = box.get_by_role("button", name="Save changes")
    save.click()
    expect(box.get_by_role("alert").last).to_have_text("Nothing here has changed.")
    expand(page, "What files can be called, and how large they can be")
    fill(box, What_is_in_the_files=f"PNG\n{NASTY}", Largest_file="")
    save.click()
    expect(said).to_contain_text("The channel was changed.")
    expect(page.locator("main")).to_be_focused()  # as the button that was is gone
    note = page.locator(".notes li").first
    expect(note).to_contain_text("Changed by it/alice: content was empty; largest file in bytes was \"500000\".")
    box = expand(page, "Close it down, or open it again")
    expect(box).to_contain_text("1 subscription depends on it.")
    fill(box, Stage="closed", What_to_tell="Use lab/new")
    box.get_by_role("button", name="Change stage").click()
    expect(page.get_by_text("This channel is closed.")).to_be_visible()
    expect(page.get_by_text("Add a publisher")).to_have_count(0)
    page.goto(base + "/lab/images/subscriptions/analysis")
    box = expand(page, "Change this subscription")
    review = box.get_by_label("Ask whether it is still needed on")
    before = review.input_value()
    review.focus()
    page.keyboard.press("Backspace")  # now it is half a date
    box.get_by_role("button", name="Save changes").click()
    expect(box.get_by_text("This is not complete.")).to_be_visible()
    assert server.api("v1/lab/images/subscriptions/analysis")["review_by"] == before
    review.fill("")
    box.get_by_role("button", name="Save changes").click()
    expect(said).to_contain_text("The subscription was changed.")
    assert server.api("v1/lab/images/subscriptions/analysis")["review_by"] is None
    page.goto(base + "/lab/images/publishers/microscope")
    fill(expand(page, "Change this publisher"), Longest_time="")
    page.get_by_role("button", name="Save changes").click()
    expect(said).to_contain_text("The publisher was changed.")
    fill(expand(page, "It will publish nothing more"), Why="Broken for good")
    page.get_by_role("button", name="End publisher").click()
    expect(page.get_by_text("It ended")).to_be_visible()
    expect(page.get_by_text("Change this publisher")).to_have_count(0)
    ok("changing records, and only what was meant")

    # People: passwords, roles, and accounts that must stop.
    page.goto(base + "/lab/-/accounts/eve")
    box = expand(page, "Give a temporary password")
    box.get_by_role("button", name="Make a temporary password").click()
    temporary = page.locator(".once .code").inner_text()
    secrets.append(temporary)
    eve = new_page(browser, problems)
    eve.goto(server.url)
    sign_in(eve, "lab/eve", temporary)
    choose(eve, temporary, "eve chose this one")
    expect(eve.get_by_role("heading", level=1)).to_contain_text("attention")
    expect(eve.get_by_role("link", name="History")).to_have_count(0)
    eve.goto(base + "/lab/-")
    heading(eve, "lab")
    expect(eve.get_by_text("Add a channel", exact=True)).to_have_count(0)
    expect(eve.get_by_text("Only a channel manager of this group")).to_be_visible()

    page.get_by_role("link", name="lab", exact=True).click()
    fill(expand(page, "Let somebody manage them"), Account="lab/eva")
    page.get_by_role("button", name="Make channel manager").click()
    expect(page.locator("[aria-invalid]")).to_have_count(1)
    fill(page.locator("details", has_text="Let somebody manage them"), Account="lab/eve")
    page.get_by_role("button", name="Make channel manager").click()
    expect(said).to_have_text("lab/eve now manages channels here.")
    eve.get_by_role("link", name="Channels").click()
    eve.goto(base + "/lab/-")
    box = expand(eve, "Add a channel")
    fill(box, Name="new", What_it_is_for="More pictures", Team="Microscopy", Who_can_subscribe="open")
    box.get_by_role("button", name="Create channel").click()
    heading(eve, "lab/new")
    eve.goto(base + "/lab/-")
    expect(eve.get_by_text("Add an account", exact=True)).to_have_count(0)
    eve.get_by_role("link", name="scope").click()
    heading(eve, "lab/scope")
    expect(eve.get_by_text("Secrets and certificates")).to_have_count(0)
    eve.goto(base + "/lab/-/audit")
    expect(eve.locator(".notes li").first).to_contain_text("lab/eve created channel lab/new.")
    expect(eve.locator(".notes li", has_text="ended publisher lab/images:microscope")).to_contain_text("Broken for good")
    eve.goto(base + "/-/audit")
    heading(eve, "This page could not be shown")

    box = expand(page, "Add an account")
    fill(box, Name="once")
    sent = []
    page.on("request", lambda r: sent.append(r.url) if r.method == "POST" else None)
    box.get_by_role("button", name="Create account").dblclick()
    heading(page, "lab/once")
    assert len(sent) == 1, f"pressing twice sent it {len(sent)} times"
    page.go_back()
    heading(page, "lab")
    page.get_by_role("button", name="Take this away").click()
    expect(page.get_by_role("button", name="Leave it")).to_be_focused()
    page.get_by_role("button", name="Leave it").click()
    page.get_by_role("button", name="Take this away").click()
    page.get_by_role("button", name="Take it away").click()
    expect(said).to_have_text("lab/eve no longer manages channels here.")
    eve.goto(base + "/lab/new")
    heading(eve, "lab/new")
    expect(eve.get_by_text("Change this channel")).to_have_count(0)
    box = expand(eve, "Subscribe to this channel")
    fill(box, Name="eve", What_it_is_for="Looking", Team="Me")
    box.get_by_role("button", name="Subscribe").click()
    heading(eve, "eve")
    assert server.api("v1/lab/new/subscriptions/eve")["accounts"] == ["lab/eve"]
    eve.get_by_role("link", name="lab/eve").click()
    fill(expand(eve, "Make a secret"), Title="My laptop")
    eve.get_by_role("button", name="Make secret").click()
    secrets.append(eve.locator(".once .code").inner_text())
    eve.get_by_role("button", name="I have it").click()
    eve.get_by_role("button", name="Revoke").click()
    eve.get_by_role("button", name="Revoke it").click()
    expect(eve.get_by_text("You have none.")).to_be_visible()

    page.goto(base + "/lab/-/accounts/eve")
    expand(page, "Make it an administrator").get_by_role("button").click()
    page.get_by_role("button", name="Make it an administrator").click()
    expect(said).to_have_text("lab/eve is an administrator.")
    page.goto(base + "/-/settings")
    expect(page.locator("main li")).to_have_text(["it/alice", "lab/eve"])
    expect(page.locator("dl")).to_contain_text(f"127.0.0.1:{server.management}")
    version = server.run("version").split()[1]
    expect(page.locator("main p").first).to_have_text(f"This is Panama {version}.")
    page.get_by_role("link", name="lab/eve").click()
    expand(page, "Take away that it is an administrator").get_by_role("button").click()
    page.get_by_role("button", name="Take it away").click()
    expect(said).to_have_text("lab/eve is no longer an administrator.")
    box = expand(page, "Disable this account")
    expect(box).to_contain_text("It has a part in 1 thing")
    box.get_by_role("button", name="Disable it").click()
    box.get_by_role("button", name="Disable it").click()
    expect(page.get_by_text("so it can do nothing")).to_be_visible()
    eve.get_by_role("link", name="Channels").click()
    heading(eve, "Sign in to Panama")
    eve.context.close()
    page.goto(base + "/it/-/accounts/alice")
    box = expand(page, "Disable this account")
    expect(box).to_contain_text("This is you.")
    box.get_by_role("button", name="Disable it").click()
    box.get_by_role("button", name="Disable it").click()
    expect(box.get_by_role("alert")).to_contain_text("last administrator")
    ok("passwords, roles, and accounts that must stop")

    # A system that need not prove who it is.
    page.goto(base + "/lab/-/accounts/reader")
    change = expand(page, "Change this account")
    expand(page, "Go without a secret")
    fill(change, What_it_is="person", Where_it_is_believed="10.1.2.3")
    save = change.get_by_role("button", name="Save changes")
    save.click()
    expect(change.get_by_text("Only a system can be believed without proof")).to_be_visible()
    fill(change, What_it_is="system", Where_it_is_believed="10.1.2.3/24")
    save.click()
    expect(change.get_by_text("did you mean 10.1.2.0/24?")).to_be_visible()
    fill(change, Where_it_is_believed=" 10.1.2.0/24\n\n2001:db8::5 via 10.0.0.1 ")
    save.click()
    expect(said).to_have_text("The account was changed.")
    expect(page.locator("dd", has_text="Whatever has one of these addresses can pass for it.")).to_contain_text("2001:db8::5 via 10.0.0.1")
    expect(expand(page, "Make it an administrator")).to_contain_text("make it a secret first")
    page.get_by_role("link", name="lab", exact=True).click()
    expect(page.locator("tr", has_text="reader")).to_contain_text("Needs no proof from some places")
    ok("a system that need not prove who it is")

    # A certificate, and the history of all this.
    subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes", "-keyout", "c.key", "-out", "c.pem", "-days", "10", "-subj", "/CN=scope"], cwd=server.folder, check=True, capture_output=True)
    page.goto(base + "/lab/-/accounts/scope")
    box = expand(page, "Register a certificate")
    fill(box, Title="Its own", The_certificate_itself="nonsense")
    box.get_by_role("button", name="Register certificate").click()
    expect(page.locator("[aria-invalid]")).to_have_count(1)
    fill(box, The_certificate_itself=(server.folder / "c.pem").read_text())
    box.get_by_role("button", name="Register certificate").click()
    expect(page.locator("tr", has_text="Its own")).to_contain_text("Expires")
    page.get_by_role("link", name="History").click()
    heading(page, "History")
    expect(page.locator(".notes li").first).to_contain_text("it/alice gave lab/scope a certificate.")
    page.get_by_role("button", name="Show older").click()
    expect(page.locator(".notes li").last).to_contain_text("created group it")
    text = page.locator("main").inner_text()
    assert "undefined" not in text and "[object" not in text, text
    for secret in secrets:
        assert secret not in text, "a secret is in the history"
    server.secrets += secrets
    ok("certificates and the history")


MORE = """
groups:
  isp:
    accounts:
      hand: {kind: person}
      other: {kind: person}
    channels:
      logs:
        publishers:
          byhand: {purpose: Odd ones, team: Hands, accounts: [isp/hand]}
        subscriptions:
          mine: {purpose: Looking, team: Hands, accounts: [isp/hand]}
          idle: {purpose: Nothing yet, team: Hands, accounts: [isp/other]}
          jobs: {purpose: Rendering, team: Hands, accounts: [isp/hand, isp/other], queue: true}
      reports:
        purpose: Reports
        team: Hands
        naming: {pattern: "[a-z_]+[.]csv", template: "x-{name}"}
        max_file_bytes: 40000000
        publishers:
          first: {purpose: Reports, team: Hands, accounts: [isp/hand]}
          second: {purpose: Reports, team: Hands, accounts: [isp/hand]}
"""


def transferring(server, browser, problems):
    folder = server.folder / "files"
    folder.mkdir()
    (folder / "more.yaml").write_text(MORE)
    server.manage("apply", "files/more.yaml")

    def file(name, data):
        (folder / name).write_bytes(data)
        return folder / name

    def person(name, url=server.url):
        page = new_page(browser, problems)
        page.goto(url)
        temporary = server.manage("password", f"isp/{name}").strip()
        server.secrets.append(temporary)
        sign_in(page, f"isp/{name}", temporary)
        choose(page, temporary, f"{name} chose this one")
        expect(page.get_by_role("heading", level=1)).to_contain_text("attention")
        return page

    wire = Wire(server.management)
    page, base = person("hand", f"http://127.0.0.1:{wire.port}/"), f"http://127.0.0.1:{wire.port}/#"
    said, uploads = page.locator("#said"), page.locator(".uploads > li")
    sent = []  # what every request to send a file said about it
    page.on("request", lambda r: sent.append(r.headers.get("content-range")) if r.method == "PUT" else None)

    # The browser's own fingerprints, against somebody else's.
    page.evaluate("async () => { window.files = await import('/files.js'); }")
    whole = os.urandom((8 << 20) + 200)
    for size in (0, 1, 55, 56, 63, 64, 65, 119, 120, 128, (4 << 20) - 1, 4 << 20, (4 << 20) + 1, len(whole)):
        page.evaluate("() => document.getElementById('try')?.remove()")
        page.evaluate("() => document.body.append(Object.assign(document.createElement('input'), { type: 'file', id: 'try' }))")
        page.locator("#try").set_input_files(file("try", whole[:size]))
        got = page.evaluate("() => files.fingerprint(document.getElementById('try').files[0])")
        assert got == f"sha256-{hashlib.sha256(whole[:size]).hexdigest()}-{size}", (size, got)
    big = file("big", b"")  # more bits than fit in 32
    os.truncate(big, 520 << 20)
    page.locator("#try").set_input_files(big)
    got = page.evaluate("() => files.fingerprint(document.getElementById('try').files[0])")
    with open(big, "rb") as f:
        assert got == f"sha256-{hashlib.file_digest(f, 'sha256').hexdigest()}-{520 << 20}", got
    page.reload()
    ok("fingerprints of files of every awkward size")

    # Publishing, with a name that the channel does not like at first.
    page.goto(base + "/isp/reports")
    chooser = page.get_by_label("Files to publish")
    expect(page.get_by_label("Description")).to_be_hidden()
    chooser.set_input_files([file("Q3 report (final).csv", b"a,b\n"), file("empty.csv", b""), big])
    expect(page.get_by_text("big is larger than 40 MB")).to_be_visible()
    expect(uploads).to_have_count(2)
    expect(uploads.nth(0).get_by_label("Name in the channel")).to_have_value("Q3_report_final.csv")
    expect(uploads.nth(0)).to_contain_text("takes only names that match")
    expect(uploads.nth(1)).to_contain_text("The channel will call it x-empty.csv.")
    expect(uploads.nth(1)).to_contain_text("Nobody else can see it until you publish it.")
    page.get_by_label("Publish as").select_option("second")
    page.get_by_label("Description").fill(f"Très bien {NASTY}")
    page.get_by_role("button", name="Publish 2 files").click()
    expect(uploads.nth(1)).to_contain_text("Published as x-empty.csv.")
    expect(uploads.nth(0).get_by_role("alert")).to_contain_text("takes only names that match")
    uploads.nth(0).get_by_label("Name in the channel").fill("final.csv")
    expect(uploads.nth(0)).to_contain_text("The channel will call it x-final.csv.")
    page.get_by_role("button", name="Publish", exact=True).click()
    expect(said).to_have_text("Q3 report (final).csv was published.")
    row = page.locator("tr", has_text="x-final.csv")
    expect(row).to_contain_text("Très bien <img")
    expect(row).to_contain_text("second")
    expect(page.get_by_label("Description")).to_be_hidden()
    row.get_by_role("link").click()
    heading(page, "x-final.csv")
    expect(page.get_by_text("Nobody. No subscription was owed it")).to_be_visible()
    ok("publishing with a browser")

    # A connection that breaks halfway, while somebody looks at another page.
    data = os.urandom(30_000_000)
    page.goto(base + "/isp/reports")
    sent.clear()
    wire.cut = 20_000_000
    chooser.set_input_files(file("large.csv", data))
    page.get_by_role("button", name="Publish", exact=True).click()
    expect(uploads).to_contain_text("The connection was lost. It will carry on by itself.")
    page.evaluate("() => { location.hash = '#/~/files'; }")
    expect(page.get_by_text("This page keeps trying.")).to_be_visible()
    wire.down = False
    expect(page.locator("#said")).to_have_text("large.csv was published.", timeout=30_000)
    ranges = [r for r in sent if r and "*" not in r]
    assert len(ranges) == 1 and re.fullmatch(r"bytes \d+-29999999/30000000", ranges[0]) and int(ranges[0][6:].split("-")[0]) > 1_000_000, (sent, (server.folder / "log").read_text().splitlines()[-12:])
    newest = server.api("v1/isp/reports/messages?limit=1")["items"][0]
    assert newest["name"] == "x-large.csv" and newest["fingerprint"] == f"sha256-{hashlib.sha256(data).hexdigest()}-30000000", newest
    ok("an upload that carries on after the connection was lost")

    # Leaving halfway, coming back, and choosing the same file again.
    data = os.urandom(30_000_000)
    heading(page, "Your files")
    into = page.get_by_label("Put files in your staging area")
    wire.cut = 20_000_000
    into.set_input_files(file("again.csv", data))
    expect(uploads).to_contain_text("The connection was lost.")
    asked = []

    def leave(dialog):
        asked.append(dialog.type)
        wire.down = False  # and not before, or the upload might finish first
        dialog.accept()

    page.once("dialog", leave)
    page.reload()
    assert asked == ["beforeunload"], "leaving during an upload should ask first"
    expect(uploads).to_contain_text(re.compile(r"Only \d+% of it has arrived"))
    sent.clear()
    wire.cut = 2_000_000
    into.set_input_files(folder / "again.csv")
    into.set_input_files(folder / "again.csv")  # which changes nothing
    expect(uploads.filter(has_text="The connection was lost.")).to_have_count(1)
    expect(uploads).to_have_count(1)  # it took the place of what was there
    wire.down = False
    expect(uploads.filter(has_text="It has arrived, and nobody else can see it.")).to_have_count(1, timeout=20_000)
    expect(uploads).to_have_count(1)
    assert [r for r in sent if r and "*" not in r], f"it began again: {sent}"

    # Publishing it to several channels at once, or to none.
    box = expand(page, "Publish it")
    box.get_by_role("button", name="Publish").click()
    expect(box.get_by_text("Choose at least one channel.")).to_be_visible()
    box.get_by_label("isp/logs", exact=True).check()
    box.get_by_label("isp/reports as first").check()
    box.get_by_label("Name").fill("Wrong.CSV")
    box.get_by_role("button", name="Publish").click()
    expect(box.get_by_text("takes only names that match")).to_be_visible()
    assert "Wrong" not in str(server.api("v1/isp/logs/messages")), "it was published to one channel and not to the other"
    box.get_by_label("Name").fill("again.csv")
    box.get_by_role("button", name="Publish").click()
    expect(said).to_have_text("Published to isp/logs as again.csv, and to isp/reports as x-again.csv.")
    expect(page.get_by_text("It is empty.")).to_be_visible()

    # What the server has already is not sent again.
    sent.clear()
    into.set_input_files(folder / "again.csv")
    expect(uploads).to_contain_text("It has arrived")
    assert sent == ["bytes */30000000"], sent
    page.get_by_role("button", name="Discard").click()
    page.get_by_role("button", name="Discard it").click()
    expect(page.get_by_text("It is empty.")).to_be_visible()
    ok("leaving an upload and coming back, several channels at once, and what is there already")

    # Refusals, and other things that cannot go on.
    quota = lambda n: (file("quota.yaml", f"groups: {{isp: {{accounts: {{hand: {{kind: person, staging_quota_bytes: {n}}}}}}}}}".encode()), server.manage("apply", "files/quota.yaml"))
    quota(1000)
    into.set_input_files(file("over.csv", b"x" * 1001))
    expect(uploads.get_by_role("alert")).to_contain_text("Staging area is full")
    quota("null")
    uploads.get_by_role("button", name="Try again").click()
    expect(uploads).to_contain_text("It has arrived")
    page.goto(base + "/isp/logs")
    chooser.set_input_files(file("changing.csv", b"one"))
    expect(uploads).to_contain_text("It has arrived")
    uploads.get_by_role("button", name="Remove").click()
    expect(uploads).to_have_count(0)
    expect(chooser).to_be_focused()
    wire.fail()
    chooser.set_input_files(file("changing.csv", os.urandom(3_000_000)))
    expect(uploads).to_contain_text("The connection was lost.")
    file("changing.csv", b"two")
    wire.down = False
    expect(uploads.get_by_role("alert")).to_contain_text("This file can no longer be read.", timeout=20_000)
    uploads.get_by_role("button", name="Remove").click()

    wire.cut = 20_000_000  # and now when some of it has gone
    chooser.set_input_files(file("changing.csv", os.urandom(30_000_000)))
    expect(uploads).to_contain_text("The connection was lost.")
    file("changing.csv", b"three")
    wire.down = False
    expect(uploads.get_by_role("alert")).to_contain_text("This file can no longer be read.", timeout=20_000)
    uploads.get_by_role("button", name="Remove").click()

    # What checks a file has to be fetched too.
    wire.fail()
    chooser.set_input_files(file("early.csv", b"early"))
    expect(uploads).to_contain_text("The connection was lost.")
    wire.down = False
    expect(uploads).to_contain_text("It has arrived", timeout=20_000)
    uploads.get_by_role("button", name="Remove").click()

    # Dropping files, in the right place and in the wrong one.
    drop = """([at, folder]) => {
      const data = new DataTransfer();
      data.items.add(new File(["dropped"], "dropped.txt"));
      if (folder) DataTransferItem.prototype.webkitGetAsEntry = () => ({ isDirectory: true });
      return !document.querySelector(at).dispatchEvent(new DragEvent("drop", { dataTransfer: data, bubbles: true, cancelable: true }));
    }"""
    assert page.evaluate(drop, ["h1", False]), "a file dropped in the wrong place would replace the page"
    expect(uploads).to_have_count(0)
    page.evaluate(drop, [".drop", False])
    expect(uploads).to_contain_text("It has arrived")
    uploads.get_by_role("button", name="Remove").click()
    page.evaluate(drop, [".drop", True])
    expect(page.get_by_text("dropped.txt is a folder.")).to_be_visible()
    expect(uploads).to_have_count(0)
    ok("refusals, files that change, and files that are dropped")

    # Collecting: only what was saved whole counts.
    page.goto(base + "/isp/logs/subscriptions/mine")
    row = page.locator("tr", has_text="again.csv")
    with page.expect_download() as download:
        row.get_by_role("link", name="Download").click()
    assert download.value.suggested_filename == "again.csv"
    download.value.save_as(folder / "saved (1).csv")
    assert (folder / "saved (1).csv").read_bytes() == data, "what was downloaded is not what was sent"
    file("short.csv", data[:-1])
    file("damaged.csv", data[:-1] + bytes([data[-1] ^ 1]))
    have = page.get_by_label("Say that you have them")
    have.set_input_files([folder / "short.csv", folder / "damaged.csv"])
    expect(page.locator(".results li.lost-text")).to_have_count(2)
    waiting = lambda: server.api("v1/isp/logs/subscriptions/mine")["pending_messages"]
    before = waiting()
    have.set_input_files([folder / "saved (1).csv"])
    expect(said).to_have_text("1 file is whole, and marked as collected.")
    expect(row).to_have_count(0)
    assert waiting() == before - 1
    page.goto(base + "/isp/logs")
    page.locator("tr", has_text="again.csv").get_by_role("link").click()
    heading(page, "again.csv")
    expect(page.locator("tr", has_text="mine")).to_contain_text("Collected")
    expect(page.get_by_role("link", name="Download it for mine")).to_be_visible()
    expect(page.get_by_role("link", name="Download it for jobs")).to_have_count(0)  # it has to be taken first
    expect(page.get_by_text("as an administrator")).to_have_count(0)
    ok("collecting with a browser, and noticing what did not arrive whole")

    # Work: taking it, losing it to somebody else, and finishing it.
    page.goto(base + "/isp/logs/subscriptions/jobs")
    page.get_by_role("button", name="Take the next file").click()
    expect(said).to_have_text("You have taken again.csv.")
    other = person("other")
    other.goto(server.url + "#/isp/logs/subscriptions/jobs")
    other.get_by_role("button", name="Take the next file").click()
    expect(other.locator("#said")).to_have_text("Nothing is waiting in the queue.")
    expect(other.locator("tr", has_text="again.csv")).to_contain_text("isp/hand")
    expect(other.get_by_role("link", name="Download")).to_have_count(0)
    other.get_by_role("button", name="Put it back").click()
    expect(other.get_by_text("Take it from isp/hand, and put it back")).to_be_visible()
    other.get_by_role("button", name="Put it back").click()
    expect(other.locator("#said")).to_have_text("again.csv is back in the queue.")
    page.get_by_role("button", name="Done").click()
    page.get_by_role("button", name="It is done").click()
    expect(page.locator(".sure [role=alert]")).to_be_visible()  # it is not theirs any more
    other.get_by_role("button", name="Take the next file").click()
    expect(other.locator("tr", has_text="again.csv")).to_contain_text("Taken 2 times")
    other.get_by_role("link", name="Files", exact=True).click()
    with other.expect_download() as download:
        other.get_by_role("link", name="Download").click()
    assert open(download.value.path(), "rb").read() == data
    other.get_by_role("button", name="Done").click()
    other.get_by_role("button", name="It is done").click()
    expect(other.locator("#said")).to_have_text("again.csv is done.")
    assert server.api("v1/isp/logs/subscriptions/jobs")["pending_messages"] == 0

    # Withdrawing.
    page.goto(base + "/isp/logs")
    page.locator("tr", has_text="again.csv").get_by_role("link").click()
    heading(page, "again.csv")
    other.goto(server.url + page.url.split("/", 3)[3])
    heading(other, "again.csv")
    expect(other.get_by_text("It should not have been published")).to_have_count(0)
    box = expand(page, "It should not have been published")
    box.get_by_role("button", name="Withdraw it").click()
    expect(page.locator("[aria-invalid]")).to_have_count(1)
    fill(box, Why="It has last month's figures")
    box.get_by_role("button", name="Withdraw it").click()
    expect(page.get_by_text("by isp/hand. It has last month's figures.")).to_be_visible()
    expect(page.get_by_role("link", name="Download it")).to_have_count(0)
    expect(page.locator("tr", has_text="idle")).to_contain_text("No longer owed")
    ok("work, and withdrawing a file")

    # Nobody's uploads go on for whoever is next.
    page.goto(base + "/isp/logs")
    wire.cut = 20_000_000
    chooser.set_input_files(file("left.csv", os.urandom(30_000_000)))
    expect(uploads).to_contain_text("The connection was lost.")
    expect(page.locator("#sending")).to_have_text(re.compile(r"\d+%"))
    wire.down = False
    page.get_by_role("navigation").get_by_role("link", name="isp/hand").click()
    page.get_by_role("button", name="Sign out").click()
    heading(page, "Sign in to Panama")
    sent.clear()
    page.wait_for_timeout(3000)
    assert sent == [], f"it went on: {sent}"
    page.context.close()
    other.context.close()
    ok("uploads end with whoever started them")


def joining(server, browser, manager, problems):
    """Subscribing with and without a backlog, and hearing about new files."""
    (server.folder / "join.yaml").write_text("""
groups:
  club:
    accounts: {maker: {kind: system}, dana: {kind: person}, eli: {kind: system}}
    channels:
      results:
        purpose: Results
        team: Club
        access: open
        publishers: {maker: {purpose: Results, team: Club, accounts: [club/maker]}}
""")
    server.manage("apply", "join.yaml")
    server.manage("secret", "club/maker", "--output", "maker.curlrc")

    def publish(name):
        (server.folder / name).write_text(name)
        env = {**os.environ, "PANAMA_URL": f"http://127.0.0.1:{server.transfer}", "PANAMA_CURL": "maker.curlrc", "NO_PROXY": "*"}
        subprocess.run(["sh", ROOT / "client/panama.sh", "send", name, "club/results"], cwd=server.folder, env=env, check=True, capture_output=True)

    publish("old.csv")
    publish("older.csv")
    page = new_page(browser, problems)
    page.clock.install()
    page.goto(server.url)
    temporary = server.manage("password", "club/dana").split()[0]
    server.secrets.append(temporary)
    sign_in(page, "club/dana", temporary)
    choose(page, temporary, "several unrelated words")
    expect(page.get_by_role("heading", level=1)).to_contain_text("attention")
    expect(page.get_by_role("heading", name="Waiting for you")).to_have_count(0)

    # Without a backlog, nothing is there, and nobody claims that it is collected.
    said = page.locator("#said")
    page.goto(server.url + "#/club/results")
    box = expand(page, "Subscribe to this channel")
    fill(box, Name="later", What_it_is_for="Only new ones", Team="Club")
    box.get_by_role("button", name="Subscribe").click()
    heading(page, "later")
    expect(page.locator("main")).to_contain_text("Nothing has been collected yet. Nothing is waiting.")
    expect(page.locator("main")).not_to_contain_text("It is being collected")
    expect(page.locator("dt", has_text="Began with")).to_have_count(0)

    # With one, what was there is waiting.
    page.goto(server.url + "#/club/results")
    expect(page.locator("tr", has_text="later")).to_contain_text("Nothing yet")
    box = expand(page, "Subscribe to this channel")
    fill(box, Name="everything", What_it_is_for="Looking around", Team="Club")
    box.get_by_label("Which files it begins with").select_option(label="Every file that the channel still has")
    box.get_by_role("button", name="Subscribe").click()
    heading(page, "everything")
    expect(page.locator("main")).to_contain_text("Nothing has been collected yet. 2 files are waiting")
    expect(page.locator("dd", has_text="Every file that the channel still had")).to_have_count(1)
    expect(page.locator("tr", has_text="older.csv")).to_have_count(1)

    # The page says so when more arrive, without looking as if somebody asked, and
    # without throwing away what somebody is writing.
    news = page.locator(".news")
    page.clock.fast_forward(61_000)
    page.wait_for_timeout(300)
    expect(news).to_have_count(0)
    note = expand(page, "Add a note").get_by_label("Note")
    note.fill("Half a thought")
    asked = []
    page.on("request", lambda r: asked.append(r.url) if r.url.endswith("/messages") else None)
    publish("new.csv")
    page.clock.fast_forward(61_000)
    expect(news).to_contain_text("This has changed since you opened it. 3 files are waiting now.")
    assert asked == [], f"it asked for the files by itself: {asked}"
    expect(note).to_have_value("Half a thought")
    news.get_by_role("button", name="Show it as it is").click()
    expect(page.locator("tr", has_text="new.csv")).to_have_count(1)
    expect(news).to_have_count(0)

    # The first page has them too, and keeps up.
    page.get_by_role("link", name="Attention").click()
    waiting = page.locator(".watch").first.locator("li")
    expect(page.get_by_role("heading", name="Waiting for you")).to_have_count(1)
    expect(waiting).to_have_text(["3 files in everything on club/results.", "1 file in later on club/results."])
    publish("newer.csv")
    left = []
    page.on("request", lambda r: left.append(r.url) if "/subscriptions/everything" in r.url else None)
    page.clock.fast_forward(61_000)
    expect(waiting).to_have_text(["4 files in everything on club/results.", "2 files in later on club/results."])

    page.clock.fast_forward(61_000)
    page.wait_for_timeout(300)
    assert left == [], f"a page that nobody sees goes on asking: {left}"

    # Collecting for one subscription changes nothing for the other.
    waiting.last.get_by_role("link").click()
    heading(page, "later")
    page.locator("input[type=file]").set_input_files([server.folder / "new.csv", server.folder / "newer.csv"])
    expect(said).to_have_text("2 files are whole, and marked as collected.")
    expect(page.locator("main")).to_contain_text("It is being collected. Nothing is waiting.")
    page.get_by_role("link", name="Attention").click()
    expect(waiting).to_have_text(["4 files in everything on club/results."])
    page.context.close()

    # Somebody who only wants to look.
    page = new_page(browser, problems)
    page.clock.install()
    page.goto(server.url)
    sign_in(page, "club/dana", "several unrelated words")
    page.goto(server.url + "#/club/results")
    box = expand(page, "Subscribe to this channel")
    fill(box, Name="look", What_it_is_for="Curiosity", Team="Club", What_depends_on_it="Everything")
    box.get_by_label("How files are collected").select_option("courtesy")
    box.get_by_label("Which files it begins with").select_option(label="Every file that the channel still has")
    box.get_by_role("button", name="Subscribe").click()
    expect(box.get_by_text("Nothing can depend on a courtesy subscription")).to_be_visible()
    fill(box, What_depends_on_it="")
    box.get_by_role("button", name="Subscribe").click()
    heading(page, "look")
    main = page.locator("main")
    expect(main).to_contain_text("It is a courtesy: it only shows what the channel has.")
    expect(page.locator("dd", has_text="Every file that the channel has")).to_have_count(1)
    expect(page.get_by_role("heading", name="What there is")).to_have_count(1)
    expect(page.locator("tbody tr")).to_have_count(4)
    for no in "Say that you have them", "It is broken, and will be fixed", "It is still needed", "Safe until", "Show more":
        expect(page.get_by_text(no, exact=True).locator("visible=true")).to_have_count(0)
    with page.expect_download() as download:
        page.locator("tr", has_text="old.csv").get_by_role("link", name="Download").click()
    assert open(download.value.path()).read() == "old.csv"
    page.reload()
    expect(page.locator("tbody tr")).to_have_count(4)  # just as before
    asked = []
    page.on("request", lambda r: asked.append(r.url) if r.url.endswith("/look/messages") else None)
    page.clock.fast_forward(61_000)
    page.wait_for_timeout(300)
    expect(page.locator(".news")).to_have_count(0)
    publish("newest.csv")
    page.clock.fast_forward(61_000)
    expect(page.locator(".news")).to_contain_text("Something was published since you opened this.")
    assert asked == [], f"it asked for the files by itself: {asked}"
    page.get_by_role("button", name="Show it as it is").click()
    expect(page.locator("tbody tr")).to_have_count(5)

    # It is no reason to go and collect anything.
    page.get_by_role("link", name="Attention").click()
    expect(page.locator(".watch").first).to_contain_text("5 files in everything on club/results.")
    expect(page.locator(".watch").first).not_to_contain_text("look on")
    page.get_by_role("link", name="Files", exact=True).click()
    expect(page.locator("tr", has_text="look on club/results")).to_contain_text("Curiosity")
    expect(page.get_by_role("heading", name="To look at")).to_have_count(1)
    page.goto(server.url + "#/club/results")
    expect(page.locator("tr", has_text="Curiosity")).to_contain_text("Only looks")
    page.locator("tr", has_text="newest.csv").get_by_role("link").first.click()
    expect(page.get_by_role("link", name="Download it for look")).to_have_count(1)
    expect(page.locator("tr", has_text="look")).to_have_count(0)  # nobody was owed it there

    # A long list comes in parts.
    page.route(re.compile("/look/messages$"), lambda route: route.fulfill(json=route.fetch().json() * 200))
    page.goto(server.url + "#/club/results/subscriptions/look")
    expect(page.locator("tbody tr")).to_have_count(1000)
    page.route(re.compile("/look/messages.after="), lambda route: route.fulfill(json=[{"message": "x", "fingerprint": "sha256-0-1", "name": "last.csv", "publisher": "maker", "published": "2026-12-26T00:00:00Z"}]))
    page.get_by_role("button", name="Show more").click()
    expect(page.locator("tbody tr")).to_have_count(1001)
    expect(page.locator("tbody tr").last).to_contain_text("last.csv")
    expect(page.get_by_role("button", name="Show more")).to_be_hidden()
    page.context.close()

    # Whoever manages it can change what is about it, but not what it is.
    manager.goto(server.url + "#/club/results/subscriptions/look")
    box = expand(manager, "Change this subscription")
    for no in "How files are collected", "What depends on it", "Which files it begins with":
        expect(box.get_by_label(no)).to_have_count(0)
    expect(manager.get_by_text("It is broken, and will be fixed")).to_have_count(0)
    expect(manager.get_by_text("It is not needed any more")).to_have_count(1)
    fill(box, Title="Only curious")
    box.get_by_role("button", name="Save changes").click()
    expect(manager.locator("main")).to_contain_text("Only curious")
    assert server.api("v1/club/results/subscriptions/look")["courtesy"]

    # Accounts that share a view are told what that means.
    manager.goto(server.url + "#/club/results")
    box = expand(manager, "Add a subscription")
    expect(box).to_contain_text("They share one view")
    fill(box, Name="both", What_it_is_for="Sharing", Team="Club", Accounts_that_can_collect="club/dana club/eli")
    box.get_by_role("button", name="Create subscription").click()
    heading(manager, "both")
    shared = "They share one view: as soon as one of them has confirmed a file, it is gone for the others."
    expect(manager.locator("dd", has_text="club/dana, club/eli")).to_contain_text(shared)
    expect(expand(manager, "Change this subscription").get_by_label("Which files it begins with")).to_have_count(0)
    manager.goto(server.url + "#/club/results/subscriptions/later")
    heading(manager, "later")
    expect(manager.locator("dd", has_text=shared)).to_have_count(0)
    ok("subscribing with a backlog, without, and as a courtesy, and hearing of new files")


FLOW = """
groups:
  guide:
    accounts: {maker: {kind: system}, eli: {kind: system}, worker: {kind: system}}
    channels:
      data:
        purpose: Trying the commands
        team: Testers
        publishers: {source: {purpose: Data, team: Testers, accounts: [guide/maker]}}
        subscriptions:
          every: {purpose: Data, team: Testers, accounts: [guide/eli]}
          shared: {purpose: Data, team: Testers, accounts: [guide/worker], queue: true}
          curious: {purpose: Data, team: Testers, accounts: [guide/eli], courtesy: true, backlog: true}
"""
# What needs no explanation, because the choices explain themselves or everybody knows it.
OBVIOUS = {"Stage", "What it is", "Current password", "The temporary password", "New password again", "Password", "Find in the help"}


def guiding(server, browser, page, problems):
    # For somebody who is not signed in: every page, and every link in it.
    reader = new_page(browser, problems)
    asked = set()
    reader.on("request", lambda r: asked.add(r.url.removeprefix(server.url).split("#")[0]))
    reader.goto(server.url)
    heading(reader, "Sign in to Panama")
    reader.get_by_role("link", name="Signing in with a browser").click()
    heading(reader, "Accounts and signing in")
    expect(reader.locator("#signing-in-with-a-browser")).to_be_in_viewport()
    reader.get_by_role("banner").get_by_role("link", name="Help").click()
    heading(reader, "Help")
    article = reader.locator("article")
    todo, seen, files = ["#/-/help"], set(), set()
    while todo:
        to = todo.pop()
        seen.add(to)
        reader.goto("about:blank")  # or this could look at the page before
        reader.goto(server.url + to)
        part = to.split("/")[4] if to.count("/") == 4 and "/reference/" not in to else None
        try:
            expect(article.locator("h1")).to_be_visible()
            expect(reader).to_have_title(article.locator("h1").inner_text() + " - Panama")
            if part:
                expect(article.locator(f'[id="{part}"]')).to_be_in_viewport()
        except AssertionError as e:
            raise AssertionError(f"{to}: {e}") from None
        text = article.evaluate("e => { const c = e.cloneNode(true); c.querySelectorAll('code').forEach(x => x.remove()); return c.textContent; }")
        for mark in "**", "](", "```", "|--", "undefined", "[object", "`":
            assert mark not in text, f"{to} has {mark!r} in it: ...{text[max(0, text.find(mark) - 60):][:120]}..."
        for link in reader.locator(".help a").evaluate_all("all => all.map(a => a.getAttribute('href'))"):
            if link.startswith("#"):
                assert link.startswith("#/-/help"), link
                if link not in seen and link not in todo:
                    todo.append(link)
            elif link.startswith("/files/"):
                files.add(link)
            else:
                assert link.startswith("https://docs.victoriametrics.com/"), link
    assert len(seen) > 140 and len(files) > 5, (len(seen), files)
    for file in files:
        assert reader.request.get(server.url.rstrip("/") + file).status == 200, file
    assert all(re.match(r"(\w+\.\w+$|help/|files/|v1/~$|$)", a) for a in asked), asked
    for wrong in "nothing", "reference/nothing", "reference/readLatest":  # the last is only planned
        reader.goto(server.url + f"#/-/help/{wrong}")
        heading(reader, "That is not here")

    reader.goto(server.url + "#/-/help")
    find = reader.get_by_label("Find in the help")
    find.fill("without proof")
    reader.locator(".found a").first.click()
    expect(article).to_contain_text("believed without proof")
    reader.goto(server.url + "#/-/help")
    reader.get_by_label("Find in the help").fill("zebra crossing")
    expect(reader.get_by_text("Nothing has all of these words in it.")).to_be_visible()
    reader.goto(server.url + "#/-/help/reference/createChannel")
    expect(article).to_contain_text("POST /v1/{group}/-/channels")
    expect(article).to_contain_text("max_days integer or null")
    expect(article).not_to_contain_text("readable_by")  # which is only planned
    reader.goto(server.url + "#/-/help/reference/publish")
    heading(reader, "Publish a staged file to one or more channels")
    expect(article.get_by_text("channel", exact=True).first).to_be_visible()
    expect(article.get_by_text("origin", exact=True)).to_have_count(0)
    reader.get_by_role("link", name="Sign in").click()
    heading(reader, "Sign in to Panama")
    reader.context.close()
    ok(f"{len(seen)} addresses in the help, without signing in")

    # Every other page: help about it, and an explanation of every field and word.
    (server.folder / "flow.yaml").write_text(FLOW)
    server.manage("apply", "flow.yaml")
    for who in "maker", "eli", "worker":
        server.manage("secret", f"guide/{who}", "--output", f"guide-{who}.curlrc")
    fields = words = 0
    for path in ("", "-/channels", "-/audit", "-/settings", "~", "~/files", "isp/-", "isp/logs", "isp/logs/subscriptions/billing", "isp/logs/subscriptions/capacity", "isp/logs/publishers/sites",
                 "lab/-/accounts/scope", "isp/-/accounts/bob", "isp/-/audit", "guide/data", "guide/data/subscriptions/curious", "lab/images/subscriptions/analysis"):
        page.goto("about:blank")
        page.goto(server.url + "#/" + path)
        about = page.locator("main > .about a").last
        expect(about).to_be_visible()
        assert about.get_attribute("href") in seen, f"{path}: {about.get_attribute('href')} is not in the help"
        page.evaluate("document.querySelectorAll('details').forEach(d => d.open = true)")
        for box in page.locator(".opens").all():
            expect(box.locator("dl, .commands").first).to_be_visible()
            words += box.locator("dt").count()
        assert page.locator("main .wrong:visible").count() == 0, path
        for label, hint in page.locator("main").locator("input:not([type=file]):not([hidden]), select, textarea").evaluate_all(
                "all => all.map(i => [i.labels[0].textContent, document.getElementById((i.getAttribute('aria-describedby') ?? '').split(' ')[0])?.textContent])"):
            fields += 1
            assert hint or label in OBVIOUS or label.startswith("Accounts of "), f"{path}: nothing explains {label!r}"
    assert fields > 60 and words > 20, (fields, words)
    ok(f"help on every page, for {fields} fields and {words} words")

    # The commands on the pages do what they say.
    def commands(path):
        page.goto("about:blank")
        page.goto(server.url + "#/guide/data/" + path)
        box = expand(page, "Commands for a script")
        expect(box.locator(".commands").first).to_be_visible()
        return box, box.locator(".commands code").all_inner_texts()

    def run(*parts):
        env = dict(os.environ, NO_PROXY="127.0.0.1", no_proxy="127.0.0.1")
        r = subprocess.run(["sh", "-e", "-c", "\n".join(parts).replace(" 60 ", " 1 ")], cwd=server.folder, env=env, capture_output=True, text=True, timeout=60)
        assert r.returncode == 0, (parts, r)
        assert "example" not in "".join(parts) and "lab" not in "".join(parts), parts

    def got():
        found = sorted(server.folder.glob("*.report.csv"))
        texts = [f.read_text() for f in found]
        for f in found:
            f.unlink()
        return texts

    box, (setup, send, with_curl) = commands("publishers/source")
    expect(box).to_contain_text("They need its secret, in a file called guide-maker.curlrc.")
    expect(box).to_contain_text("only the server's own machine can transfer files")
    box.get_by_role("button", name="Copy").nth(1).click()
    expect(page.locator("#said")).to_contain_text(re.compile("^Copied|press Ctrl"))
    for how, text in (send, "one"), (with_curl, "two"):
        (server.folder / "report.csv").write_text(text)
        run(setup, how)
    _, (setup, collect, with_curl) = commands("subscriptions/every")
    run(setup, collect)
    assert got() == ["one", "two"]
    (server.folder / "report.csv").write_text("three")
    run(commands("publishers/source")[1][0], send)
    run(setup, with_curl)
    assert got() == ["three"]
    _, parts = commands("subscriptions/curious")
    run(*parts)
    assert got() == ["one", "two", "three"]
    run(*parts)
    assert got() == []
    _, parts = commands("subscriptions/shared")
    run(*parts)
    assert (server.folder / "job.dat").read_text() == "three"
    left = [(s["name"], s["pending_messages"]) for s in server.api("v1/guide/data/impact")["subscriptions"] if s["pending_messages"]]
    assert left == [], left
    ok("commands from the pages, run as they are")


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
    expect(page.locator(".notes li").first).to_contain_text("it/alice")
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

    managing(server, browser, page, problems)

    transferring(server, browser, problems)
    joining(server, browser, page, problems)
    guiding(server, browser, page, problems)

    # Changing a password, and what becomes of other sessions.
    elsewhere = new_page(browser, problems)
    elsewhere.goto(server.url)
    sign_in(elsewhere, "it/alice", good)
    expect(elsewhere.get_by_role("heading", level=1)).to_contain_text("attention")
    page.get_by_role("navigation").get_by_role("link", name="it/alice").click()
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
    for path in "#/", "#/-/channels", "#/isp/logs", "#/isp/logs/subscriptions/capacity", "#/~", "#/lab/-", "#/lab/-/accounts/scope", "#/-/audit", "#/-/settings", "#/-/help", "#/-/help/accounts", "#/-/help/api", "#/-/help/reference", "#/-/help/reference/createChannel":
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
    for secret in (*server.secrets, good, "another good password", temporary, cookies[0]["value"]):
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
