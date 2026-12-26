#!/usr/bin/env python3
"""Runs the commands in the guide, in the order that somebody would who follows it.

It needs Go, Python, curl 7.82 or later, and openssl.

    python3 test/guide.py

After ```sh in the guide is a name for the commands. Each has to be used below, or be
in ELSEWHERE with a reason. ```yaml and a name is a file. The commands are run as they
are, except that names of machines and directories are replaced.
"""
import contextlib
import os
import pathlib
import re
import shutil
import signal
import subprocess
import tempfile
import time

from uiserver import ROOT, free_port, ok

GUIDE = ROOT / "docs/guide"
ELSEWHERE = {
    "vmagent": "was tested by hand; the appendix of the specification says how",
    "X-Forwarded-For": "test/proxies.sh does this, with real proxies",
    "-T FILE http": "has words in it for somebody to replace; internal/api tests it",
}


def blocks():
    for page in sorted(GUIDE.glob("*.md")):
        for info, text in re.findall(r"^```(.*)\n((?:.*\n)*?)```$", page.read_text(), re.M):
            yield page.name, info, text


# In place of the program, so that a server runs in the background until the end.
SHIM = """#!/bin/sh
[ "$1" = serve ] || exec "{dir}/bin/real" "$@"
"{dir}/bin/real" "$@" >"$3.log" 2>&1 & echo $! >>"{dir}/pids"
for i in 1 2 3 4 5 6 7 8 9 10; do grep -q "for=management" "$3.log" && exit; sleep .3; done
cat "$3.log" >&2; exit 1
"""


class Reader:
    """Somebody who follows the guide."""

    def __init__(self, folder):
        self.dir = pathlib.Path(folder)
        self.ports = {name: free_port() for name in ("8480", "8481", "restored", "restored 2", "new", "new 2")}
        (self.dir / "bin").mkdir()
        subprocess.run(["go", "build", "-o", self.dir / "bin/real", "./cmd/panama"], cwd=ROOT, check=True)
        (self.dir / "bin/panama").write_text(SHIM.format(dir=self.dir))
        (self.dir / "bin/panama").chmod(0o755)
        self.commands, self.used = {}, set()
        for page, info, text in blocks():
            kind, _, name = info.partition(" ")
            if kind == "sh" and name == "elsewhere":
                assert any(x in text for x in ELSEWHERE), f"{page} has commands that nobody runs:\n{text}"
            elif kind in ("sh", "yaml") and name:
                key = (page.removesuffix(".md"), name)
                assert key not in self.commands, f"{key} is there twice"
                self.commands[key] = text
            else:
                assert kind != "sh", f"{page} has commands without a name:\n{text}"

    def real(self, text):
        p = self.ports
        for a, b in (("panama.example:8480", f"127.0.0.1:{p['8480']}"), ("panama.example:8481", f"127.0.0.1:{p['8481']}"), ("old:8481", f"127.0.0.1:{p['8481']}"),
                     ("new:8481", f"127.0.0.1:{p['new 2']}"), ("10.0.0.3", "127.0.0.1"), ("old.curlrc", "admin.curlrc"), ("/srv/", f"{self.dir}/srv/"), ("isp-ops", "lab"), ("frobnicator-logs", "results")):
            text = text.replace(a, b)
        return text

    def run(self, page, name, **env):
        self.used.add((page, name))
        return self.shell(self.real(self.commands[page, name]), **env)

    def shell(self, text, **env):
        # Together with what sets the variables, as in one window.
        env = {**os.environ, "PATH": f"{self.dir}/bin:{os.environ['PATH']}", "NO_PROXY": "127.0.0.1", "no_proxy": "127.0.0.1", **env}
        r = subprocess.run(["sh", "-e", "-c", text], cwd=self.dir, env=env, capture_output=True, text=True, timeout=100, stdin=subprocess.DEVNULL)
        assert r.returncode == 0 and "FAIL" not in r.stderr, f"{text}\nsaid {r.returncode}:\n{r.stdout}{r.stderr}"
        return r.stdout

    def save(self, page, name):
        self.used.add((page, name))
        (self.dir / name).write_text(self.real(self.commands[page, name]))

    def settings(self, where, transfer, management):
        (self.dir / "srv" / where / "panama.yaml").write_text(
            f'transfer: {{listen: "127.0.0.1:{self.ports[transfer]}"}}\nmanagement: {{listen: "127.0.0.1:{self.ports[management]}"}}\nmetrics: {{listen: ""}}\nfree_space_floor_percent: 0\n')

    def stop(self):
        pids = [int(p) for p in (self.dir / "pids").read_text().split()] if (self.dir / "pids").exists() else []
        for p in pids:
            with contextlib.suppress(ProcessLookupError):
                os.kill(p, signal.SIGTERM)
        for _ in range(100):  # because they are not children of this
            if not any(pathlib.Path(f"/proc/{p}/cmdline").exists() and pathlib.Path(f"/proc/{p}/cmdline").read_bytes() for p in pids):
                break
            time.sleep(0.1)


def follow(r):
    (r.dir / "srv").mkdir()
    # The settings have to be changed before it starts, or the ports might be taken.
    init, serve = r.real(r.commands["server", "start"]).splitlines()
    r.used.add(("server", "start"))
    r.shell(init)
    r.settings("panama", "8480", "8481")
    r.shell(serve)
    assert len(r.run("server", "password").split()[-1]) > 10
    assert "# Collecting files" in r.run("index", "files")
    assert (r.dir / "panama.sh").read_bytes() == (ROOT / "client/panama.sh").read_bytes()
    ok("starting a server")

    r.save("channels", "lab.yaml")
    r.run("channels", "apply")
    r.run("accounts", "secrets")
    said = r.run("api", "formats")
    assert "lab/eli" in said and '"account"' in said, said
    r.run("api", "change")
    assert "one line for each measurement" in r.shell(r.real('curl -sS -K admin.curlrc http://panama.example:8481/v1/lab/results'))
    assert r.run("accounts", "source").strip() == "127.0.0.1"
    ok("setting up a flow")

    def publish(what, text, name="report.csv"):
        (r.dir / name).write_text(text)
        r.shell(r.real(r.commands["publishing", "setup"] + r.commands["publishing", what].replace("report.csv", name)))
        r.used |= {("publishing", "setup"), ("publishing", what)}

    def collect(what, account="lab-eli.curlrc"):
        r.used |= {("collecting", "setup"), ("collecting", what)}
        return r.shell(r.real(r.commands["collecting", "setup"].replace("lab-eli.curlrc", account) + r.commands["collecting", what].replace(" 60 ", " 1 ")))

    def saved(name="report.csv"):
        got = sorted(r.dir.glob(f"*.{name}"))
        texts = [x.read_text() for x in got]
        for x in got:
            x.unlink()
        return texts

    def waiting(subscription="eli"):
        return r.shell(r.real(f"curl -sS -K lab-eli.curlrc http://panama.example:8480/v1/lab/results/subscriptions/{subscription}/messages")).count("\n")

    publish("publish", "one")
    publish("publish-curl", "two")
    assert waiting() == 2
    collect("collect")
    assert saved() == ["one", "two"] and waiting() == 0
    collect("collect")  # when there is nothing
    assert saved() == []
    publish("publish-curl", "three")
    publish("publish", "four")
    collect("collect-curl")
    assert saved() == ["three", "four"] and waiting() == 0
    collect("collect-curl")
    assert saved() == []
    collect("look")
    assert saved() == ["one", "two", "three", "four"]
    collect("look")
    assert saved() == []
    publish("publish", "five")
    collect("look")
    assert saved() == ["five"] and waiting() == 1
    ok("sending, collecting and only looking")

    for text in "six", "seven":
        (r.dir / "job.csv").write_text(text)
        r.shell(r.real(r.commands["publishing", "setup"] + r.commands["publishing", "publish"].replace("report.csv lab/results", "job.csv lab/jobs")))
    # Something that shows that each job was there for the work.
    shown = r.commands["collecting", "queue"].replace("  # Do the work", "  { cat job.dat; echo; } &&\n  # Do the work")
    assert shown != r.commands["collecting", "queue"]
    r.used.add(("collecting", "queue"))
    said = r.shell(r.real(r.commands["collecting", "setup"].replace("lab-eli", "lab-worker") + shown.replace(" 60 ", " 1 ")))
    assert said.split() == ["six", "seven"], said
    assert collect("queue", "lab-worker.curlrc") == ""
    ok("sharing work")

    shutil.copy(ROOT / "examples/private-ca.sh", r.dir)
    r.run("certificates", "ca")
    r.run("certificates", "certificate")
    for name in "ca.crt", "server.crt", "server.key":
        assert (r.dir / "ca" / name).stat().st_size > 0, name
    ok("making certificates")

    r.run("moving", "dump")
    # The editor of somebody who only changes the ports.
    editor = r.dir / "bin/edit"
    editor.write_text(f"#!/bin/sh\nsed -i 's/:{r.ports['8480']}\"/:{r.ports['restored']}\"/; s/:{r.ports['8481']}\"/:{r.ports['restored 2']}\"/' \"$1\"\n")
    editor.chmod(0o755)
    r.run("moving", "restore", EDITOR=str(editor))
    there = f"http://127.0.0.1:{r.ports['restored']}/v1/lab/results/subscriptions/eli/messages"
    identity = r.shell(f"curl -fsS -K lab-eli.curlrc {there}").split()[0]
    assert r.shell(f"curl -fsS -K lab-eli.curlrc {there}/{identity}/content") == "five"
    ok("a copy of a whole server")

    r.shell(r.real("panama init --data /srv/new --admin it/admin --output new.curlrc"))
    r.settings("new", "new", "new 2")
    r.shell(r.real("panama serve --data /srv/new"))
    r.save("moving", "deprecated.yaml")
    r.run("moving", "deprecate")
    r.run("moving", "move")
    r.run("moving", "fill")
    there = f"http://127.0.0.1:{r.ports['new']}/v1/lab/results/subscriptions/eli/messages"
    identity = r.shell(f"curl -fsS -K lab-eli.curlrc {there}").split()[0]
    assert r.shell(f"curl -fsS -K lab-eli.curlrc {there}/{identity}/content") == "five"
    ok("moving a channel")

    r.save("gateways", "portal.yaml")
    r.run("gateways", "portal")
    said = r.run("gateways", "portal-list")
    assert '"name":"report.csv"' in said, said
    ok("an account for a gateway")

    left = set(r.commands) - r.used
    assert not left, f"nobody ran {left}"


def main():
    with tempfile.TemporaryDirectory(prefix="panama-guide-") as folder:
        r = Reader(folder)
        try:
            follow(r)
        finally:
            r.stop()


if __name__ == "__main__":
    main()
