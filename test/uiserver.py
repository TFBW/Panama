"""A real server, with something in it, for the tests of the browser UI."""
import base64
import contextlib
import json
import os
import pathlib
import re
import socket
import subprocess
import threading
import time
import urllib.request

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
        self.secrets = []  # which must not be in the log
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

    def client(self, who, *args):
        """Uses the shell client, with a secret that was saved from the browser."""
        (self.folder / "cells.png").write_text("cells")
        env = dict(os.environ, PANAMA_URL=f"http://127.0.0.1:{self.transfer}", PANAMA_CURL=str(self.folder / f"{who}.curlrc"), NO_PROXY="127.0.0.1", no_proxy="127.0.0.1")
        return subprocess.run([ROOT / "client/panama.sh", *args], cwd=self.folder, env=env, check=True, capture_output=True, text=True).stdout

    def api(self, path):
        user = re.search(r'user = "(.*)"', (self.folder / "alice.curlrc").read_text())[1]
        r = urllib.request.Request(self.url + path, headers={"Authorization": "Basic " + base64.b64encode(user.encode()).decode()})
        return json.load(self.opener.open(r))

    def stop(self):
        self.process.terminate()
        assert self.process.wait(20) == 0, "the server did not stop cleanly"
        self.log.close()


class Wire:
    """Passes connections on to a server, and can break them."""

    def __init__(self, port):
        self.to, self.cut, self.down, self.open = port, None, False, set()
        self.listener = socket.create_server(("127.0.0.1", 0))
        self.port = self.listener.getsockname()[1]
        threading.Thread(target=self.accept, daemon=True).start()

    def accept(self):
        with contextlib.suppress(OSError):
            while True:
                here = self.listener.accept()[0]
                if self.down:
                    here.close()
                    continue
                there = socket.create_connection(("127.0.0.1", self.to))
                self.open |= {here, there}
                for a, b, up in (here, there, True), (there, here, False):
                    threading.Thread(target=self.carry, args=(a, b, up), daemon=True).start()

    def carry(self, a, b, up):
        """Sends on what arrives. If cut is a number, that many more bytes going up break everything."""
        with contextlib.suppress(OSError):
            while data := a.recv(65536):
                if up and self.cut is not None:
                    self.cut -= len(data)
                    if self.cut < 0:
                        self.cut = None
                        # When a connection breaks, whatever the server has not read yet is lost.
                        # That can be all of it, if the disk is busy, so give it time.
                        time.sleep(1)
                        self.fail()
                        break
                b.sendall(data)
        self.close({a, b})

    def fail(self):
        """Breaks every connection, and takes no more until down is False."""
        self.down = True
        self.close(set(self.open))

    def close(self, some):
        self.open -= some
        for s in some:
            with contextlib.suppress(OSError):
                s.shutdown(socket.SHUT_RDWR)  # which wakes whoever is reading
            s.close()


def ok(what):
    print("ok:", what, flush=True)
