#!/usr/bin/env python3
"""A short test of the browser UI in browsers other than Chrome.

test/browser.py tests much more, but only in Chrome. This is to find out whether
another browser differs. It uses WebDriver, which works with the browser that
you have installed:

    pip install selenium
    python3 test/webdriver.py firefox    needs Firefox
    python3 test/webdriver.py webkit     needs WebKitWebDriver, which comes with
                                         webkit2gtk-driver in Debian and Ubuntu.
                                         This is the engine that Safari uses.
    python3 test/webdriver.py safari     needs a Mac
"""
import os
import sys
import tempfile
import time

from selenium import webdriver
from selenium.webdriver.common.by import By
from selenium.webdriver.support.ui import WebDriverWait

from uiserver import Server, ok


def start(name):
    if name == "firefox":
        options = webdriver.FirefoxOptions()
        options.add_argument("-headless")
        options.set_preference("network.proxy.type", 0)
        return webdriver.Firefox(options=options)
    if name == "safari":
        return webdriver.Safari()
    if name == "webkit":
        options = webdriver.WebKitGTKOptions()
        options.binary_location = os.environ.get("MINIBROWSER", "/usr/lib/x86_64-linux-gnu/webkit2gtk-4.1/MiniBrowser")
        options.add_argument("--automation")
        service = webdriver.WebKitGTKService(executable_path=os.environ.get("WEBKITWEBDRIVER", "/usr/bin/WebKitWebDriver"))
        return webdriver.WebKitGTK(options=options, service=service)
    sys.exit(__doc__)


class Page:
    def __init__(self, driver, url):
        self.driver, self.url = driver, url

    def until(self, what, condition):
        def check(_):
            try:
                return condition()
            except Exception:  # it was replaced while being looked at
                return False
        try:
            return WebDriverWait(self.driver, 10).until(check)
        except Exception as e:
            raise AssertionError(f"no {what}; the page says:\n{self.text()}") from e

    def text(self):
        return self.driver.find_element(By.TAG_NAME, "body").text

    def heading(self, text):
        self.until(f"heading {text!r}", lambda: text in self.driver.find_element(By.TAG_NAME, "h1").text)

    def sees(self, text):
        self.until(text, lambda: text in self.text())

    def go(self, path):
        self.driver.get(self.url + path)

    def fill(self, label, value, within=None):
        def find():
            for e in (within or self.driver).find_elements(By.TAG_NAME, "label"):
                if e.text.strip() == label and e.is_displayed():
                    return self.driver.find_element(By.ID, e.get_attribute("for"))
        e = self.until(f"field {label!r}", find)
        e.clear()
        e.send_keys(value)

    def press(self, text):
        def find():
            for e in self.driver.find_elements(By.CSS_SELECTOR, "button, summary, a"):
                if e.text.strip() == text and e.is_displayed():
                    return e
        self.until(f"button {text!r}", find).click()


def test(server, driver, name):
    page = Page(driver, server.url)
    page.go("")
    page.heading("Sign in to Panama")
    temporary = server.manage("password", "it/alice").strip()
    page.fill("Account", "it/alice")
    page.fill("Password", "wrong")
    page.press("Sign in")
    page.sees("Unknown account or wrong password.")
    page.fill("Password", temporary)
    page.press("Sign in")
    page.heading("Choose a password")
    page.fill("The temporary password", temporary)
    page.fill("New password", "correct horse battery")
    page.fill("New password again", "correct horse battery")
    page.press("Set password")
    page.heading("attention")
    assert driver.execute_script("return document.cookie") == "", "scripts can read the cookie"
    server.send("one.log")
    time.sleep(1.5)
    driver.refresh()
    page.sees("billing on isp/logs has 1 file waiting")
    page.go("#/isp/logs")
    page.heading("isp/logs")
    page.sees("Collected by 0 of 2")
    page.go("#/isp/logs/subscriptions/billing")
    page.heading("billing")
    assert len(driver.find_elements(By.CSS_SELECTOR, ".course .stop")) == 3, "the time line is not there"
    page.press("Copy message")
    page.until("sign that it was copied", lambda: "cop" in driver.find_element(By.ID, "said").text.lower())
    page.press("We are asking the wrong people")
    page.fill("Contact", "Erin")
    page.press("Change contact")
    page.sees("The contact was changed.")
    page.press("It is not needed any more")
    page.press("End subscription")
    page.sees("Say why.")
    page.fill("Why, and who said so", "Erin")
    page.press("End subscription")
    page.sees("This subscription ended")
    ok(f"signing in, looking around and following up, in {name}")

    page.go("#/isp/logs/subscriptions/capacity")
    page.heading("capacity")
    page.press("Commands for a script")
    page.sees("sh panama.sh ack isp/logs/capacity")
    page.go("#/-/help/collecting/from-a-script")
    page.heading("Collecting files")
    page.until("the right part of the page", lambda: abs(driver.execute_script("return document.getElementById('from-a-script').getBoundingClientRect().top")) < 100)
    page.go("#/-/help/reference/createChannel")
    page.heading("Create a channel")
    page.sees("max_days integer or null")
    ok(f"help, in {name}")

    # Making and changing things.
    page.go("#/isp/-")
    page.heading("isp")
    page.press("Add a channel")
    page.fill("Name", "made")
    page.fill("What it is for", "Trying another browser")
    page.press("How long files are kept")
    page.fill("Keep every file for at least, in days", "soon")
    page.press("Create channel")
    page.sees("This must be a number, without any units.")
    page.fill("Keep every file for at least, in days", "5")
    page.press("Create channel")
    page.sees("This is required.")
    page.fill("Team", "ISP Operations")
    page.press("Create channel")
    page.heading("isp/made")
    page.sees("Every file is kept for at least 5 days")
    page.press("Add a subscription")
    page.fill("Name", "new")
    page.fill("What it is for", "Trying")
    page.fill("Team", "Testers")
    page.press("Add to the list")
    page.press("Create subscription")
    page.heading("new")
    page.press("Change this subscription")
    page.press("Save changes")
    page.sees("Nothing here has changed.")
    page.go("#/isp/-/accounts/site")
    page.heading("isp/site")
    page.press("Make a secret")
    page.fill("Title", "For the test")
    page.press("Make secret")
    page.sees("panama_")
    page.press("Copy")
    page.sees("Copied.")
    page.press("I have it")
    page.until("the secret to go", lambda: "panama_" not in page.text())
    page.go("#/-/audit")
    page.sees("it/alice gave isp/site a secret.")
    assert "undefined" not in page.text() and "[object" not in page.text(), page.text()
    ok(f"making and changing things, in {name}")

    # Files, both ways.
    contents = server.folder / "contents.yaml"
    contents.write_text("""
groups: {it: {accounts: {alice: {kind: person, staging_quota_bytes: 200000000}}}, isp: {channels: {files: {
  purpose: Trying, team: Me, publishers: {me: {purpose: Trying, team: Me, accounts: [it/alice]}},
  subscriptions: {me: {purpose: Trying, team: Me, accounts: [it/alice]}}}}}}""")
    server.manage("apply", "contents.yaml")
    odd = server.folder / "Odd name (1).bin"
    odd.write_bytes(os.urandom(9_000_001))
    large = server.folder / "large.bin"
    large.touch()
    os.truncate(large, 200_000_001)
    page.go("#/isp/files")
    page.heading("isp/files")
    chooser = lambda: page.until("place for files", lambda: driver.find_element(By.CSS_SELECTOR, "input[type=file]"))
    chooser().send_keys(str(odd))
    page.sees("It has arrived. Nobody else can see it until you publish it.")
    page.press("Publish")
    page.sees("Published as Odd_name_1.bin.")
    chooser().send_keys(str(large))
    page.sees("Staging area is full")  # and not that the connection was lost
    page.press("Remove")
    page.go("#/isp/files/subscriptions/me")
    page.heading("me")
    page.sees("Odd_name_1.bin")
    chooser().send_keys(str(large))
    page.sees("is not the same as any file that is waiting")
    chooser().send_keys(str(odd))
    page.sees("1 file is whole, and marked as collected.")
    page.sees("Nothing is waiting.")
    assert server.api("v1/isp/files/subscriptions/me")["pending_messages"] == 0
    ok(f"publishing and collecting, in {name}")
    if len(sys.argv) > 2:
        driver.save_screenshot(sys.argv[2])
    page.go("#/~")
    page.press("Sign out")
    page.heading("Sign in to Panama")
    ok(f"signing out, in {name}")


def main():
    name = sys.argv[1] if len(sys.argv) > 1 else ""
    driver = start(name)
    try:
        with tempfile.TemporaryDirectory(prefix="panama-ui-") as folder:
            server = Server(folder)
            try:
                test(server, driver, name + " " + driver.capabilities.get("browserVersion", ""))
            finally:
                server.stop()
    finally:
        driver.quit()


if __name__ == "__main__":
    main()
