#!/usr/bin/env python3
"""Replaces containers on a disposable Docker engine and looks for their old log entries. Synthetic data only. See README.md.

sudo python3 qa/privacy/log-age/lab.py [fixtures summary detail]

It refuses an engine that holds any other container. Every scenario makes its own project. At the end it removes its containers
and networks by their IDs. It leaves its volumes, and never opens a file of Docker. Logs are read only through Docker.
"""
import argparse
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "..", "..", "deploy", "tests"))
import run as base  # noqa: E402
from run import sh, until  # noqa: E402

LABEL = "label=com.docker.compose.project="
# Each start writes a new marker. The busy one then writes far more than its three small files can hold.
SERVICE = """
  {0}:
    image: {1}
    command: [sh, -c, "echo marker-$$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \\n'); {2} exec sleep 9999"]
    network_mode: none
    stop_grace_period: 1s
    volumes: ["kept:/kept"]
    logging: {{driver: json-file, options: {{max-size: "20k", max-file: "3"}}}}"""
BUSY = "i=0; while [ $$i -lt 3000 ]; do echo filler-$$i-synthetic; i=$$((i+1)); done; echo marker-$$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \\n');"


def ids(project, kind="container"):
    args = ("ps", "--all") if kind == "container" else (kind, "ls")
    full = [] if kind == "volume" else ["--no-trunc"]
    return sh("docker", *args, "--quiet", *full, "--filter", LABEL + project).stdout.split()


def log(container):
    r = sh("docker", "logs", container, ok=False)
    return r.stdout + r.stderr


def markers(project):
    """Every marker that any container of the project still has, by service."""
    names = {i: sh("docker", "inspect", "--format", '{{index .Config.Labels "com.docker.compose.service"}}', i).stdout.strip() for i in ids(project)}
    return {(names[i], m) for i in names for m in re.findall("marker-[0-9a-f]{16}", log(i))}


def check(project, *args, **env):
    r = sh(sys.executable, HERE + "/check.py", "--project", project, *args, ok=False, env=os.environ | env)
    return r.returncode, r.stdout


def clean(project, c):
    """Only what this project's label names, by ID. Volumes stay."""
    for i in ids(project):
        sh("docker", "rm", "--force", i, ok=False)
    for i in ids(project, "network"):
        sh("docker", "network", "rm", i, ok=False)
    c.same("cleanup: no container and no network left", (ids(project), ids(project, "network")), ([], []))
    print(f"     {c.name} left on purpose: {len(ids(project, 'volume'))} volumes of {project}", flush=True)


class NoRemoval:
    """Docker's socket, except that a request to delete a container gets an error. The engine never sees it."""

    def __init__(self, path):
        self.path, self.refused = path, 0
        self.engine = os.environ.get("DOCKER_HOST", "unix:///var/run/docker.sock").removeprefix("unix://")
        self.server = socket.socket(socket.AF_UNIX)
        self.server.bind(path)
        self.server.listen(50)
        threading.Thread(target=self.accept, daemon=True).start()

    def accept(self):
        while True:
            client = self.server.accept()[0]
            engine = socket.socket(socket.AF_UNIX)
            engine.connect(self.engine)
            threading.Thread(target=self.forward, args=(client, engine, True), daemon=True).start()
            threading.Thread(target=self.forward, args=(engine, client, False), daemon=True).start()

    def forward(self, source, target, requests):
        try:
            while data := source.recv(65536):
                if requests and re.match(rb"DELETE /\S*/containers/", data):
                    self.refused += 1
                    body = b'{"message":"synthetic removal failure"}'
                    source.sendall(b"HTTP/1.1 500 Internal Server Error\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n" % len(body) + body)
                else:
                    target.sendall(data)
            target.shutdown(socket.SHUT_WR)
        except OSError:
            pass


def fixtures(c, image):
    project = "agelab-" + os.urandom(4).hex()
    with tempfile.TemporaryDirectory(prefix="agelab-") as d:
        for name, services in (("both", ("quiet", "busy", "extra")), ("one", ("quiet", "busy"))):
            with open(f"{d}/{name}.yaml", "w") as f:
                f.write("services:" + "".join(SERVICE.format(s, image, BUSY if s == "busy" else "") for s in services) + "\nvolumes: {kept: {}}\n")

        def up(name, *args, host=None, ok=True):
            env = os.environ | ({"DOCKER_HOST": host} if host else {})
            return sh("docker", "compose", "-p", project, "-f", f"{d}/{name}.yaml", "up", "--detach", *args, env=env, ok=ok).returncode

        def previous():
            with open(d + "/ids", "w") as f:
                f.write(check(project, "--list")[1])
            return set(ids(project)), markers(project)

        try:
            up("both")
            # The busy one has written its second marker, and the first has been rotated away.
            c.true("rotation dropped the busy service's first entry", until(lambda: (lambda t: "filler-2999" in t and "filler-0-" not in t and t.count("marker-") == 1)(log(f"{project}-busy-1"))))
            sh("docker", "exec", f"{project}-quiet-1", "sh", "-c", "echo synthetic > /kept/file")
            c.same("young containers: verified", check(project)[0], 0)
            old, marks = previous()
            c.same("every service has one entry to look for", sorted(s for s, _ in marks), ["busy", "extra", "quiet"])
            time.sleep(4)
            limit = ("--limit", "0.001", "--within", "0")
            c.same("past the limit: overdue", check(project, *limit)[0], 1)
            sh("docker", "compose", "-p", project, "-f", d + "/both.yaml", "restart", "--timeout", "1")
            up("both")
            c.true("restart and plain up: the old entries stay, and it is still overdue", marks <= markers(project) | {m for m in marks if m[0] == "busy"} and check(project, *limit)[0] == 1)
            old, marks = previous()

            # Docker refuses to remove anything.
            proxy = NoRemoval(d + "/sock")
            code = up("one", "--force-recreate", host="unix://" + proxy.path, ok=False)
            result = check(project, "--gone", d + "/ids")
            c.true("failed removal: Compose reports it", code != 0 and proxy.refused > 0, f"exit {code}, {proxy.refused} refused")
            c.same("failed removal: old entries are still there", bool(marks & markers(project)), True)
            c.true("failed removal: the check says so, although new containers are young", result[0] == 1 and "previous container: still there" in result[1])

            # The same again, without the fault. The third service is not in this file, so Compose must leave it.
            c.same("next attempt works", up("one", "--force-recreate"), 0)
            code, text = check(project, "--gone", d + "/ids")
            left = old & set(ids(project))
            c.same("only the service that the file does not name is left", sorted({s for s, _ in marks & markers(project)}), ["extra"])
            c.true("and the check reports it", code == 1 and text.count("still there") == len(left) == 1)
            c.same("with both files: done", up("both", "--force-recreate"), 0)
            code, text = check(project, "--gone", d + "/ids")
            c.same("all previous containers are gone", (code, old & set(ids(project))), (0, set()))
            c.same("and so are their entries, quiet and rotated", marks & markers(project), set())
            c.true("Docker knows no log for them", all("No such container" in log(i) for i in old))
            c.same("the volume kept its data", sh("docker", "exec", f"{project}-quiet-1", "cat", "/kept/file").stdout, "synthetic\n")

            one = sh("docker", "compose", "-p", project, "-f", d + "/both.yaml", "run", "--detach", "quiet", "true").stdout.strip()
            c.true("a stopped one-off container is listed", until(lambda: "quiet (one-off)" in check(project)[1] and "exited" in check(project)[1], 5))
            sh("docker", "rm", one)
            sh("docker", "create", "--label", "com.docker.compose.project=" + project, "--label", "com.docker.compose.service=forwarding",
               "--log-driver", "syslog", "--log-opt", "syslog-address=udp://127.0.0.1:9", image)
            code, text = check(project)
            c.true("another log driver: not verified", code == 2 and "forwarding: its log goes to another place" in text)
            code, text = check(project, DOCKER_HOST="unix://" + d + "/nothing")
            c.true("engine away: not verified", code == 2 and "NOT VERIFIED" in text)
        finally:
            clean(project, c)


def stack(c, detail):
    """What a replacement of the real stack costs, twice."""
    s = base.Stack(52 if detail else 51, detail, c)
    s.project = "agelab-" + os.urandom(4).hex()
    stop, thread = threading.Event(), None
    try:
        if detail:
            s.up("maintain")
            s.up("history", "collector", "api", "proxy")
            s.dc("up", "-d")
            s.enable()
        else:
            s.up()
        c.same("first account", s.bootstrap().returncode, 0)
        c.same("sign-in", s.login(), 200)

        if detail:
            s.sql("admin", "store_admin", "SYSTEM FLUSH LOGS")
            tables = "SELECT count() FROM system.tables WHERE database = 'system' AND "
            c.same("the database has no log tables", s.sql("admin", "store_admin", tables + "match(name, '_log(_[0-9]+)?$')").stdout, "0\n")
            c.same("a control: that question does find system tables", s.sql("admin", "store_admin", tables + "match(name, '^tables$')").stdout, "1\n")
            c.same("and no log files", s.dc("exec", "-T", "clickhouse", "ls", "-A", "/var/log/clickhouse-server").stdout, "")

        def traffic():
            while not stop.is_set():
                try:
                    s.send(20, .05)
                except OSError:  # nobody listens while the collector is replaced
                    time.sleep(.02)
        thread = threading.Thread(target=traffic, daemon=True)
        thread.start()
        for n in (1, 2):
            time.sleep(6)
            old, before, volumes = set(ids(s.project)), s.stored(), s.volumes()
            actor = set(re.findall(r"actor=([0-9a-zA-Z_-]+)", log(s.name("api"))))
            listed = s.dir + "/ids"
            with open(listed, "w") as f:
                f.write(check(s.project, "--list")[1])
            c.true(f"{n}: the audit log names the signed-in account by its ID", len(actor) == 1)
            away, done = [], threading.Event()

            def watch():
                while not done.is_set():
                    if s.call("GET", "/api/session")[0] not in (200, 401):
                        away.append(time.monotonic())
                    time.sleep(.1)
            w = threading.Thread(target=watch, daemon=True)
            w.start()
            start = time.monotonic()
            s.dc("up", "-d", "--force-recreate", "--wait")
            took = time.monotonic() - start
            time.sleep(1)
            done.set()
            w.join()
            code, _ = check(s.project, "--gone", listed)
            c.same(f"{n}: previous containers are gone, verified", (code, old & set(ids(s.project))), (0, set()))
            c.true(f"{n}: no log names the account any more", not any(a in log(i) for a in actor for i in ids(s.project)))
            c.same(f"{n}: everyone is signed out", s.call("GET", "/api/session")[0], 401)
            c.same(f"{n}: the account still works", s.login(), 200)
            c.same(f"{n}: the same volumes", s.volumes(), volumes)
            time.sleep(4)
            c.true(f"{n}: earlier totals stay, and new ones arrive", s.stored() > before)
            gaps = s.gaps()
            c.true(f"{n}: each replacement is one gap", len(gaps) == n, gaps)
            if detail:
                seen = s.flows()
                c.true(f"{n}: details are still there", isinstance(seen, list) and bool(seen))
                at = time.monotonic()
                c.true(f"{n}: new details arrive", until(lambda: isinstance(s.flows(), list) and s.flows() > seen, 60, .5), f"after {time.monotonic() - at + 4:.0f} s more")
            print(f"     {c.name} measured {n}: command {took:.1f} s, page away {away[-1] - away[0] if away else 0:.1f} s, collection gap {gaps[-1] if gaps else 0:.0f} s", flush=True)
    finally:
        stop.set()
        if thread:
            thread.join(10)
        clean(s.project, c)
        shutil.rmtree(s.dir)


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    p.add_argument("names", nargs="*", metavar="fixtures|summary|detail")
    p.add_argument("--image", default="busybox:1.37", help="for the fixtures")
    a = p.parse_args()
    work = {"fixtures": lambda c: fixtures(c, a.image), "summary": lambda c: stack(c, False), "detail": lambda c: stack(c, True)}
    names = a.names or list(work)
    if set(names) - set(work):
        p.error("unknown scenario")
    if sh("docker", "ps", "--all", "--quiet").stdout.split():
        sys.exit("This engine already has containers. Use an empty, disposable one.")
    base.TAG = os.environ.get("FLOWWATCH_TAG", "local")
    checks = [base.Checks(n) for n in names]
    for c in checks:  # one after the other: the check counts every 5Tuple container on the engine, and the times must be fair
        c.start = time.monotonic()
        c.guard(lambda: work[c.name](c))
    failed = sum(c.failed for c in checks)
    print(f"{sum(c.count for c in checks) - failed} of {sum(c.count for c in checks)} checks passed")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
