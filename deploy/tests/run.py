#!/usr/bin/env python3
"""Runs the private stack with synthetic traffic on loopback. See ../README.md.

sudo python3 deploy/tests/run.py [--build] [--browser] [settings summary detail gateway writer overflow overflow-detail]

Every scenario has its own Compose project, volumes, addresses and secrets, and removes them at the end.
"""
import argparse
import http.client
import io
import json
import os
import re
import shlex
import shutil
import signal
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone

HERE = os.path.dirname(os.path.abspath(__file__))
DEPLOY = os.path.dirname(HERE)
sys.path.insert(0, os.path.join(DEPLOY, "..", "lab"))
from flowlab import ipfix  # noqa: E402

PASSWORD = "synthetic-password-0001"
ACCOUNTS = "/var/lib/accounts/accounts.json"
HISTORY = "/var/lib/flowwatch/history.db"
PRIVATE = ("192.0.2.66", "198.51.100.66", "50123")  # addresses and a port that only details may hold
FIELDS = [(8, 4), (12, 4), (7, 2), (11, 2), (4, 1), (1, 8)]
DETAIL_ONLY = {"clickhouse", "migrate", "provision", "maintain", "writer", "enable", "disable", "verify-gateway", "unverify-gateway"}


def sh(*cmd, ok=True, phase=None, timeout=150, **kw):
    """Pass secrets as input only. With a phase, a failure says just that and the exit code, not what the command was or printed."""
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, **kw)
    except subprocess.TimeoutExpired:
        raise RuntimeError(f"{phase or ' '.join(cmd[:12])}: not done after {timeout} s") from None
    if ok and r.returncode and phase:
        raise RuntimeError(f"{phase}: exit {r.returncode}")
    if ok and r.returncode:
        raise RuntimeError(f"{' '.join(cmd[:12])}: exit {r.returncode}\n{r.stdout[-1500:]}{r.stderr[-1500:]}")
    return r


def until(test, seconds=20, pause=.2):
    end = time.monotonic() + seconds
    while True:
        value = test()
        if value or time.monotonic() > end:
            return value
        time.sleep(pause)


class Checks:
    def __init__(self, name, out=None):
        self.name, self.count, self.failed, self.skipped, self.start, self.out = name, 0, 0, [], time.monotonic(), out

    def guard(self, work):
        """A broken scenario must not hide the others."""
        try:
            work()
        except Exception as e:
            self.true(f"stopped by {type(e).__name__}", False, str(e))

    def skip(self, what):
        self.skipped.append(what)
        print(f"SKIP {self.name} {what}", file=self.out, flush=True)

    def same(self, what, got, want):
        self.true(what, got == want, got, f"expected {want!r}")

    def true(self, what, passed, *notes):
        self.count += 1
        self.failed += not passed
        note = "" if passed and len(str(notes)) > 200 else " ".join(map(str, notes if not passed else notes[:1]))
        print(f"{'ok  ' if passed else 'FAIL'} {self.name} {time.monotonic() - self.start:5.1f}s {what}: {note}", file=self.out, flush=True)


class Stack:
    def __init__(self, number, detail, checks):
        self.project, self.detail, self.checks, self.sent = f"fwtest{number}", detail, checks, 0
        self.made = detail  # scenarios change detail for a while, but teardown needs every file that made something
        self.bind, self.port = f"127.0.{number}.1", 18440 + number
        self.origin = f"https://127.0.0.1:{self.port}"
        self.dir = tempfile.mkdtemp(prefix="fwtest-")
        self.seq, self.cookie = 0, None
        self.source = os.urandom(16).hex()
        self.env = {
            "FLOWWATCH_BIND": self.bind, "FLOWWATCH_EXPORTER": f"127.0.{number}.2", "FLOWWATCH_INTERVAL": "1s",
            "FLOWWATCH_SOURCE": self.source, "FLOWWATCH_SUMMARY_RETENTION": "24h",
            "FLOWWATCH_UI_BIND": "127.0.0.1", "FLOWWATCH_UI_PORT": str(self.port), "FLOWWATCH_ORIGIN": self.origin,
            "FLOWWATCH_SECRETS": self.dir + "/secrets", "FLOWWATCH_API_NET": f"172.31.{26 + number}", "FLOWWATCH_TAG": TAG}
        sh(DEPLOY + "/secrets.sh", "summary", self.dir + "/secrets", "127.0.0.1")
        if detail:
            sh(DEPLOY + "/secrets.sh", "detail", self.dir + "/secrets")
            self.env |= {"FLOWWATCH_FLOW_OUTPUT": "on", "FLOWWATCH_DETAIL_STORAGE": "on", "FLOWWATCH_RAW_HOURS": "24",
                         "FLOWWATCH_HOURLY_DAYS": "30", "FLOWWATCH_DAILY_DAYS": "30"}

    def dc(self, *cmd, detail=None, **kw):
        files = ["-f", DEPLOY + "/compose.yaml"]
        if self.detail if detail is None else detail:
            files += ["-f", DEPLOY + "/compose.detail.yaml"]
        env = {k: v for k, v in os.environ.items() if not k.startswith("FLOWWATCH_")} | self.env
        return sh("docker", "compose", "--env-file", "/dev/null", "-p", self.project, *files, *cmd, env=env, **kw)

    def sql(self, user, secret, query, **kw):
        """Asks the database as one account. The password goes through standard input to a short-lived file in the container's memory."""
        with open(f"{self.dir}/secrets/{secret}") as f:
            login = f"header = X-ClickHouse-User: {user}\nheader = X-ClickHouse-Key: {f.read().strip()}\n"
        script = 'umask 077; f=$(mktemp) || exit; trap "rm $f" EXIT; cat > "$f"; wget -qO- --config="$f" "$@"'
        return self.dc("exec", "-T", "clickhouse", "sh", "-c", script, "wget", "--ca-certificate=/run/secrets/store_ca", "--post-data", query,
                       "https://clickhouse:8443/", input=login, phase="database query", **kw)

    def name(self, service):
        return f"{self.project}-{service}-1"

    def inspect(self, service):
        return json.loads(sh("docker", "inspect", self.name(service)).stdout)[0]

    def services(self):
        out = sh("docker", "ps", "-a", "--filter", f"label=com.docker.compose.project={self.project}",
                 "--format", '{{.Label "com.docker.compose.service"}}').stdout
        return set(out.split())

    def volumes(self):
        return set(sh("docker", "volume", "ls", "-q", "--filter", f"label=com.docker.compose.project={self.project}").stdout.split())

    def networks(self):
        return set(sh("docker", "network", "ls", "--filter", f"label=com.docker.compose.project={self.project}", "--format", "{{.Name}}").stdout.split())

    def logs(self, *services):
        r = self.dc("logs", "--no-color", "--no-log-prefix", *services)
        return r.stdout + r.stderr

    def send(self, count, pause=0.0):
        """Flow records that hold 1, 2, 3... bytes, so that sums show exactly which ones arrived."""
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
            s.bind((self.env["FLOWWATCH_EXPORTER"], 0))
            s.connect((self.bind, 2055))

            def message(*sets):
                s.send(ipfix.message(1, *sets, seq=self.seq, export_time=int(time.time())))
            message(ipfix.template_set(ipfix.template(256, FIELDS)))
            time.sleep(.05)
            for first in range(self.sent + 1, self.sent + count + 1, 20):
                rows = [ipfix.record(FIELDS, [ipfix.ip(PRIVATE[0]), ipfix.ip(PRIVATE[1]), int(PRIVATE[2]), 443, 6, n])
                        for n in range(first, min(first + 20, self.sent + count + 1))]
                message(ipfix.set_(256, *rows))
                self.seq += len(rows)
                time.sleep(.002 + pause)
            self.sent += count

    def report(self):
        r = self.dc("exec", "-T", "history", "/flowwatch-history", "report", "-db", HISTORY, "-source", self.source, ok=False)
        return json.loads(r.stdout) if r.returncode == 0 else {"totals": {}, "windows": 0, "gaps": []}

    def gaps(self):
        """Seconds of each gap since the first window."""
        r = self.report()
        first = r["status"]["oldest_window_start_utc"]
        at = datetime.fromisoformat
        return [(at(g["end_utc"]) - at(g["start_utc"])).total_seconds() for g in r["gaps"] if at(g["start_utc"]) >= at(first)]

    def stored(self):
        return int(self.report()["totals"].get("records") or 0)

    def expect_stored(self, what, want):
        until(lambda: self.stored() >= want, 15, .5)
        self.checks.same(what, self.stored(), want)

    def relay(self):
        """Counters that the relay wrote last, once it has stopped."""
        last = [x for x in self.logs("collector").splitlines() if x.startswith("relay: received=")][-1]
        return {k: int(v) for k, v in re.findall(r"(\w+)=(\d+)", last)}

    def call(self, method, path, body=None, headers=(), port=None, raw=False):
        c = http.client.HTTPSConnection("127.0.0.1", port or self.port, timeout=40,
                                        context=ssl.create_default_context(cafile=self.dir + "/secrets/ui_ca"))
        h = {"Origin": self.origin, "Sec-Fetch-Site": "same-origin"} | dict(headers)
        if self.cookie:
            h["Cookie"] = self.cookie
        if body is not None:
            h["Content-Type"] = "application/json"
        try:
            c.request(method, path, body=None if body is None else json.dumps(body), headers=h)
            r = c.getresponse()
            data = r.read()
        except OSError as e:
            return type(e).__name__, None, {}
        finally:
            c.close()
        if raw:
            return r.status, data, r.headers
        try:
            return r.status, json.loads(data), r.headers
        except ValueError:
            return r.status, None, r.headers

    def bootstrap(self):
        return self.dc("run", "--rm", "-T", "accounts", "bootstrap", "-file", ACCOUNTS, "-name", "admin", input=PASSWORD + "\n", ok=False)

    def login(self):
        self.cookie = None
        status, _, headers = self.call("POST", "/api/session", {"name": "admin", "password": PASSWORD})
        self.cookie = (headers.get("Set-Cookie") or "").split(";")[0] or None
        return status

    def range(self):
        now = datetime.now(timezone.utc)
        return {k: (now + timedelta(minutes=m)).strftime("%Y-%m-%dT%H:%M:00Z") for k, m in (("from_utc", -50), ("to_utc", 2))}

    def summaries(self):
        status, body, _ = self.call("POST", "/api/v1/windows/query", {"range": self.range()})
        return int(body["totals"]["counts"]["records"]) if status == 200 else status

    def flows(self):
        """Records and bytes in the details, read the way the page reads them."""
        status, body, _ = self.call("POST", "/api/v1/rankings/query",
                                    {"range": self.range(), "dimension": "protocol", "order_by": "bytes", "limit": 5})
        if status != 200:
            return status
        return [(int(i["totals"]["records"]), int(i["totals"]["bytes"]["value"])) for i in body["items"]]

    def expect_flows(self, what, want):
        """Stored records become visible when maintenance has checked them, about every 10 s."""
        until(lambda: self.flows() == want, 40, .5)
        got = self.flows()
        self.checks.same(what, got, want)
        if got != want:
            print(self.logs("writer", "maintain")[-3000:], flush=True)

    def enable(self):
        self.dc("run", "--rm", "-T", "enable")
        done = int(time.time())
        # A second of grace for the restart delay. After many refused starts Docker waits up to a minute.
        healthy = until(lambda: self.inspect("writer")["State"]["Health"]["Status"] == "healthy", 75, .5)
        # Packets carry whole seconds, and the writer refuses what was observed before storage was enabled.
        if not until(lambda: int(time.time()) > done, 3, .02):
            raise RuntimeError("the clock did not reach the second after enable")
        return healthy

    def disable(self):
        return self.dc("run", "--rm", "-T", "disable")

    def socket(self):
        """Whether the socket's path exists, seen by a program that may use it."""
        r = sh("docker", "run", "--rm", "--network", "none", "--user", "65532:65532", "--group-add", "65540", "--cap-drop", "ALL", "-v", f"{self.project}_flow-socket:/run/flow:ro",
               "--entrypoint", "sh", "flowwatch-private/preflight:" + TAG, "-c", "ls /run/flow/ && { test -S /run/flow/writer.sock && echo present || echo absent; }")
        return r.stdout.split()[-1]

    def running(self):
        """Start time of every running container, which changes if one is touched."""
        return {n: d["State"]["StartedAt"] for n in self.services() for d in [self.inspect(n)] if d["State"]["Running"]}

    def up(self, *args):
        self.dc("up", "-d", "--wait", *args)

    def close(self):
        """One verdict and no exception, which would hide what stopped the scenario. What cannot be listed does not count as gone."""
        wrong = []

        def attempt(what, work):
            try:
                return work()
            except Exception as e:
                wrong.append(f"{what} unverified: {type(e).__name__}: {str(e).partition(chr(10))[0]}")

        down = ("--profile", "tools", "down", "-v", "--remove-orphans", "-t", "3")
        code = attempt("down", lambda: self.dc(*down, detail=self.made, ok=False, phase="teardown").returncode)
        if code:
            wrong.append(f"down: exit {code}")
        for what, work in (("containers", self.services), ("volumes", self.volumes), ("networks", self.networks)):
            left = attempt(what, work)
            if left:
                wrong.append(f"{what} left: {' '.join(sorted(left))}")
        attempt("temporary directory", lambda: shutil.rmtree(self.dir))
        self.checks.same("teardown leaves no container, volume or network", wrong, [])


def span(rows):
    """(count, sum) of the records with these byte numbers."""
    return [(len(rows), sum(rows))]


def merged(stack, detail):
    return json.loads(stack.dc("--profile", "tools", "config", "--format", "json", detail=detail).stdout)


def helpers():
    """cat and sleep for the stand-in below, which has no path to look them up. Quoted for the shell."""
    if os.pathsep in tempfile.gettempdir():
        raise RuntimeError(f"the temporary directory has a {os.pathsep} in its name, which would split the stand-in's PATH")
    found = [shutil.which(x) for x in ("cat", "sleep")]
    if not all(x and os.path.isabs(x) for x in found):
        raise RuntimeError("cat and sleep must be in absolute directories of PATH")
    return [shlex.quote(x) for x in found]


def intercepted(c):
    """Stack.sql itself, with a made-up password and a stand-in for docker that repeats its input and then fails.

    Runs before other scenarios start processes, which could hold the new script open for a moment. Linux then refuses to run it.
    The path holds nothing else, so that no real docker can take its place."""
    cat, sleep = helpers()
    for end, want in (("exit 3", "database query: exit 3"), (f"exec {sleep} 9", "database query: not done after 1 s")):
        with tempfile.TemporaryDirectory(prefix="fwtest-") as d:
            marker, out, s = os.urandom(16).hex(), io.StringIO(), Stack.__new__(Stack)
            os.mkdir(d + "/secrets")
            with open(d + "/secrets/probe", "w") as f:
                f.write(marker + "\n")
            with open(d + "/docker", "w") as f:
                f.write(f'#!/bin/sh\ncd {shlex.quote(d)} || exit\nprintf "%s\\n" "$@" > args\n{cat} > input\n{cat} input\n{cat} input >&2\n{end}\n')
            os.chmod(d + "/docker", 0o700)
            s.dir, s.project, s.detail, s.env = d, "fwtest0", True, {"PATH": d}
            Checks("x", out).guard(lambda: s.sql("probe", "probe", "SELECT 1", timeout=1))
            text, (args, given) = out.getvalue(), [open(f"{d}/{x}").read() if os.path.exists(f"{d}/{x}") else "" for x in ("args", "input")]
            c.same(f"a database password goes to standard input only, and a failure says just '{want}'",
                   (marker in given, "SELECT 1" in args, marker in args, marker in text, text.strip().endswith("stopped by RuntimeError: " + want)), (True, True, False, False, True))


def settings(c, _):
    """The files themselves, and settings that must stop everything before it starts."""
    s = Stack(5, True, c)
    try:
        for detail in (False, True):
            m, bad = merged(s, detail), []
            for name, v in m["services"].items():
                strict = {"read_only": True, "cap_drop": ["ALL"], "security_opt": ["no-new-privileges:true"], "pull_policy": "never"}
                bad += [(name, k) for k, want in strict.items() if v.get(k) != want]
                bad += [(name, k) for k in ("mem_limit", "pids_limit", "cpus") if not v.get(k)]
                bad += [(name, k) for k in ("privileged", "cap_add", "devices", "pid", "ipc", "env_file") if v.get(k)]
                bad += [(name, "log limit")] if not v["logging"]["options"].get("max-size") else []
                bad += [(name, "host network")] if (v.get("network_mode") == "host") != (name == "collector") else []
                bad += [(name, "bind mount")] if any(x["type"] != "volume" for x in v.get("volumes", [])) else []
                bad += [(name, "port")] if bool(v.get("ports")) != (name == "proxy") else []
                bad += [(name, "image")] if not v["image"].startswith("flowwatch-private/") else []
            profile = "detail" if detail else "summary"
            c.same(f"{profile}: services that break a rule", bad, [])
            c.same(f"{profile}: published", [(p["host_ip"], p["published"]) for p in m["services"]["proxy"]["ports"]],
                   [("127.0.0.1", str(s.port))])
            c.same(f"{profile}: detail services", set(m["services"]) & DETAIL_ONLY, DETAIL_ONLY if detail else set())
            if not detail:
                text = json.dumps(m)
                c.same("summary: traces of detail", [x for x in ("FLOW_OUTPUT", "DETAIL_STORAGE", "store", "detail", "writer") if x in text], [])
            uses = {name: {x["source"] for x in v.get("secrets", [])} for name, v in m["services"].items()}
            c.same(f"{profile}: secrets of collector and history", uses["collector"] | uses["history"], set())
            if detail:
                c.same("detail: networks of the services",
                       {k: sorted(m["services"][k].get("networks") or []) for k in ("proxy", "api", "clickhouse", "writer", "collector", "history")},
                       {"proxy": ["api", "front"], "api": ["api", "store"], "clickhouse": ["store"], "writer": ["store"], "collector": [], "history": []})
        with open(DEPLOY + "/Dockerfile") as f:
            images = [x.split()[1] for x in f if x.startswith("FROM ")]
        c.same("images from outside without a digest", [x for x in images if ":" in x and "@sha256:" not in x], [])

        always = ["BIND", "EXPORTER", "INTERVAL", "SOURCE", "SUMMARY_RETENTION", "UI_BIND", "ORIGIN", "SECRETS"]
        extra = ["FLOW_OUTPUT", "DETAIL_STORAGE", "RAW_HOURS", "HOURLY_DAYS", "DAILY_DAYS"]

        def missing(name):
            env = {k: v for k, v in s.env.items() if k != "FLOWWATCH_" + name}
            r = sh("docker", "compose", "--env-file", "/dev/null", "-f", DEPLOY + "/compose.yaml", "-f", DEPLOY + "/compose.detail.yaml",
                   "config", "-q", ok=False, env={"PATH": os.environ["PATH"], "HOME": os.environ.get("HOME", "/")} | env)
            return name if r.returncode == 0 or "FLOWWATCH_" + name not in r.stderr else None
        with ThreadPoolExecutor(4) as pool:
            c.same("settings that may be missing", [x for x in pool.map(missing, always + extra) if x], [])

        good = {"UI_BIND": "192.168.1.9", "UI_PORT": "8443", "ORIGIN": "https://flow.example:8443", "SOURCE": "0" * 32, "RETAIN": "720h",
                "BIND": "10.0.0.2", "EXPORTER": "172.16.0.1", "INTERVAL": "60s", "API_NET": "172.31.26",
                "DETAIL": "1", "OUTPUT": "on", "STORAGE": "on", "RAW": "24", "HOURLY": "30", "DAILY": "3"}
        wrong = [("UI_BIND", x) for x in ("", "0.0.0.0", "8.8.8.8", "172.32.0.1", "10.0.0.256", "::", "localhost", "10.0.0.1\n0.0.0.0")]
        wrong += [("UI_PORT", "0"), ("UI_PORT", "443"), ("SOURCE", "A" * 32), ("SOURCE", "0" * 31), ("RETAIN", "0h"), ("RETAIN", "721h"), ("RETAIN", "24")]
        wrong += [("ORIGIN", x) for x in ("http://flow.example:8443", "https://flow.example", "https://flow.example:8443/", "https://a; x:8443", "https://*:8443")]
        wrong += [("ORIGIN", x) for x in ("https://8.8.8.8:8443", "https://10.0.0:8443", "https://a..b:8443", "https://-a:8443", "https://a.:8443")]
        wrong += [(k, x) for k in ("BIND", "EXPORTER") for x in ("", "8.8.8.8", "0.0.0.0", "::1", "gateway", "10.0.0.1/8")]
        wrong += [("INTERVAL", x) for x in ("", "2h", "0s", "500ms", "61m", "3601s", "60", "-1s")]
        wrong += [("API_NET", x) for x in ("", "203.0.113", "172.32.0", "127.0.0", "10.0", "10.0.0.0", "10.0.256")]
        wrong = [{k: v} for k, v in wrong] + [{"UI_PORT": p, "ORIGIN": "https://flow.example:" + p} for p in ("65536", "99999", "443")]
        wrong += [{k: v} for k, v in (("OUTPUT", "On"), ("STORAGE", "off"), ("RAW", "1"), ("RAW", "25"), ("HOURLY", "31"), ("DAILY", "2"), ("DAILY", "x"))]
        right = [{}, {"ORIGIN": "https://flow.example:65535", "UI_PORT": "65535"}, {"ORIGIN": "https://flow.example", "UI_PORT": "443"}, {"DETAIL": "", "OUTPUT": "", "STORAGE": "", "RAW": "", "HOURLY": "", "DAILY": ""},
                 {"INTERVAL": "1h"}, {"INTERVAL": "60m"}, {"INTERVAL": "3600s"}, {"API_NET": "10.0.0"}, {"API_NET": "192.168.255"}, {"BIND": "127.0.0.1"},
                 {"ORIGIN": "https://192.168.1.9:8443"}]

        def preflight(change):
            args = [x for k, v in (good | change).items() for x in ("-e", f"{k}={v}")]
            r = sh("docker", "run", "--rm", "--network", "none", "--read-only", *args, "flowwatch-private/preflight:" + TAG, ok=False)
            leak = [v for v in change.values() if len(v) > 6 and v in r.stdout + r.stderr]
            return r.returncode, leak
        with ThreadPoolExecutor(4) as pool:
            c.same("settings that preflight accepts wrongly", [w for w, r in zip(wrong, pool.map(preflight, wrong)) if r != (1, [])], [])
            c.same("settings that preflight refuses wrongly", [w for w, r in zip(right, pool.map(preflight, right)) if r[0]], [])
        s.env["FLOWWATCH_UI_BIND"] = "0.0.0.0"
        r = s.dc("up", "-d", ok=False)
        running = sh("docker", "ps", "-q", "--filter", f"label=com.docker.compose.project={s.project}").stdout
        c.same("with one unsafe setting nothing starts", (r.returncode != 0, running), (True, ""))

        # A start that cannot work must not look like a success, and a bad change must be found before it does harm.
        s.detail = False
        s.env["FLOWWATCH_UI_BIND"] = "127.0.0.1"
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as other:
            other.bind((s.bind, 2055))
            c.true("with UDP 2055 in use, up --wait fails", s.dc("up", "-d", "--wait", ok=False).returncode != 0)
            time.sleep(2)
            c.same("and the collector is not healthy", s.inspect("collector")["State"]["Health"]["Status"] == "healthy", False)
        # Docker waits longer and longer before it starts the collector again. Until then it counts as unhealthy, and --wait gives up at once.
        s.dc("stop", "collector")
        s.up()
        c.same("with the port free it works", s.inspect("collector")["State"]["Health"]["Status"], "healthy")
        before = s.running()
        s.env["FLOWWATCH_SUMMARY_RETENTION"] = "721h"
        c.true("checking a bad change first", s.dc("run", "--rm", "-T", "preflight", ok=False).returncode != 0)
        c.same("leaves every service as it was", s.running(), before)
        c.true("without that check, up is refused", s.dc("up", "-d", "--wait", ok=False).returncode != 0)
        s.env["FLOWWATCH_SUMMARY_RETENTION"] = "720h"
        s.dc("run", "--rm", "-T", "preflight")
        s.up()
        c.same("and a corrected value starts what was stopped", set(s.running()), set(before))
        s.detail = True

        before = {f: os.stat(s.dir + "/secrets/" + f).st_mtime_ns for f in os.listdir(s.dir + "/secrets")}
        sh(DEPLOY + "/secrets.sh", "detail", s.dir + "/secrets")
        sh(DEPLOY + "/secrets.sh", "summary", s.dir + "/secrets", "127.0.0.1")
        c.same("secrets.sh replaces nothing", {f: os.stat(s.dir + "/secrets/" + f).st_mtime_ns for f in os.listdir(s.dir + "/secrets")}, before)
        refused = [sh(DEPLOY + "/secrets.sh", *a, ok=False).returncode for a in
                   (["summary", "relative", "x"], ["summary", s.dir + "/x", "a,IP:1.2.3.4"], ["summary", s.dir + "/x"], ["other", s.dir + "/x"])]
        c.same("secrets.sh refuses bad arguments", refused, [1, 1, 1, 1])
    finally:
        s.close()


def isolation(c, s):
    """What the running containers are, not what the files say."""
    wrong = []
    for name in s.services() - {"preflight", "migrate", "provision"}:
        d = s.inspect(name)
        pid = d["State"]["Pid"]
        if not pid:
            wrong.append(name + " is not running")
            continue
        with open(f"/proc/{pid}/status") as f:
            status = dict(x.rstrip("\n").split(":\t", 1) for x in f if ":\t" in x)
        if "0" in status["Uid"].split() + status["Gid"].split() or int(status["CapEff"], 16) or int(status["CapBnd"], 16) or status["NoNewPrivs"] != "1":
            wrong.append(name)
        if not d["HostConfig"]["ReadonlyRootfs"] or d["HostConfig"]["Privileged"]:
            wrong.append(name)
    c.same("processes with root, a capability or a writable image", wrong, [])
    ports = {n: p for n in s.services() for p in [s.inspect(n)["HostConfig"]["PortBindings"]] if p}
    c.same("published ports", ports, {"proxy": {"8443/tcp": [{"HostIp": "127.0.0.1", "HostPort": str(s.port)}]}})
    route = [n for n in ("history", "api") + (("clickhouse", "writer") if s.detail else ())
             if re.search(r"^\w+\t00000000\t", open(f"/proc/{s.inspect(n)['State']['Pid']}/net/route").read(), re.M)]
    c.same("services with a way out", route, [])
    if s.detail:
        address = s.inspect("clickhouse")["NetworkSettings"]["Networks"][s.project + "_store"]["IPAddress"]
        r = [s.dc("exec", "-T", "proxy", "curl", "-sk", "-m", "3", *to, "https://clickhouse:8443/ping", ok=False).returncode for to in ([], ["--connect-to", f"::{address}:8443"])]
        c.true("the proxy cannot reach the database by name or address", r[0] == 6 and r[1] in (7, 28), f"curl exits {r}")
        # The host, and so the collector, can connect. Only the login protects the database there.
        ask = lambda *user: sh("curl", "-s", "-m", "4", "-o", "/dev/null", "-w", "%{http_code}", "--noproxy", "*", "--cacert", s.dir + "/secrets/store_ca",
                               "--connect-to", f"::{address}:8443", *user, "--data", "SELECT 1", "https://clickhouse:8443/", ok=False).stdout
        c.true("from the host the database refuses whoever has no password", all(x in ("401", "403") for x in (ask(), ask("-u", "admin:"), ask("-u", "fw_writer:wrong"))), ask())
    status = sh("curl", "-s", "-m", "4", "-o", "/dev/null", "-w", "%{http_code}", "--noproxy", "*", "--cacert", s.dir + "/secrets/api_ca", "--connect-to",
                f"::{s.env['FLOWWATCH_API_NET']}.3:8443", "-H", f"Host: {s.origin[8:]}", "https://api/api/v1/status", ok=False).stdout
    c.same("from the host the API refuses a direct connection", status, "403")
    env = [n for n in s.services() for x in s.inspect(n)["Config"]["Env"] or [] if re.search("PASSWORD=|KEY=", x)]
    c.same("services with a secret in the environment", env, [])


def entrance(c, s):
    c.same("signed out", s.call("GET", "/api/v1/status")[0], 401)
    c.same("first account", s.bootstrap().returncode, 0)
    c.true("a second first account is refused", s.bootstrap().returncode != 0)
    c.same("sign-in", s.login(), 200)
    for what, headers in (("another origin", {"Origin": "https://other.example"}), ("another host name", {"Host": "other.example"})):
        c.same(f"sign-in from {what}", s.call("POST", "/api/session", {"name": "admin", "password": PASSWORD}, headers)[0], 403)
    c.same("alerts and saved views, which this stack does not turn on",
           (s.call("GET", "/api/alerts")[0], s.call("POST", "/api/saved-views", {"action": "list"})[0]), (404, 404))
    status, body, h = s.call("GET", "/shell/live.html", raw=True)
    c.same("page", (status, b"<html" in body, h["X-Frame-Options"], h["Cache-Control"], f"connect-src {s.origin}/api/;" in h["Content-Security-Policy"] + ";"),
           (200, True, "DENY", "no-store", True))
    c.same("simulated pages", [s.call("GET", p, raw=True)[0] for p in
           ("/account/account.js", "/account/oidc/index.html", "/shell/index.html", "/shell/demo.js", "/charts/synthetic.js", "/ui/gallery.html", "/package.json")], [404] * 7)
    c.same("old link to sign in", [s.call("GET", p, raw=True)[2]["Location"] for p in ("/", "/account/index.html")], ["/shell/live.html", "/account/live/index.html"])


def freeze(c, s):
    """A history that stops reading must not stop the collector, and the collector must still stop in time."""
    sh("docker", "pause", s.name("history"))
    try:
        s.send(4000, .04)  # eight windows
        if s.detail:
            s.expect_flows("history frozen: details arrive", span(range(1, s.sent + 1)))
    finally:
        sh("docker", "unpause", s.name("history"))
    s.expect_stored("history frozen for 9 s: every record arrives afterwards", s.sent)
    c.same("gaps over a second", [g for g in s.gaps() if g > 1], [])

    sh("docker", "pause", s.name("history"))
    try:
        time.sleep(3)
        t = time.monotonic()
        s.dc("stop", "-t", "10", "collector")
        took = time.monotonic() - t
        c.true("collector stops in time with a frozen history", took < 3, f"{took:.1f} s with Docker's own time")
        r = s.relay()
        c.true("windows that were given up are counted", r["dropped_stop"] >= 2 and r["held"] == 0 and balanced(r), r)
    finally:
        sh("docker", "unpause", s.name("history"))
    sh("docker", "start", s.name("collector"))  # Compose would first wait until Docker checks the history again
    time.sleep(1)


def balanced(r):
    return r["received"] == r["delivered"] + r["held"] + sum(v for k, v in r.items() if k.startswith("dropped_"))


def browser(c, s):
    if not BROWSER:
        c.skip("browser journey, needs --browser")
        return
    # A Docker network that comes or goes makes Chromium drop its requests (net::ERR_NETWORK_CHANGED). So the two journeys come last, one after
    # the other: summary when detail has come this far and the rest has ended, detail when summary has ended too.
    if s.detail:
        QUIET[c.name].set()
    for name, quiet in QUIET.items():
        if name != c.name:
            quiet.wait()
    time.sleep(61 - time.time() % 60)  # the page shows whole minutes that are over
    r = sh("node", HERE + "/browser.js", s.origin, "detail" if s.detail else "summary", str(s.sent), s.name("api"), ok=False)
    print(r.stdout + r.stderr, end="")
    c.same("browser journey", r.returncode, 0)


def private(c, s):
    text = s.logs()
    c.same("addresses or passwords in logs", [p for p in PRIVATE + (PASSWORD,) if p in text], [])
    c.same("source alias in logs", s.source in text, False)


def summary(c, number):
    s, copy = Stack(number, False, c), None
    try:
        s.up()
        c.same("running services", s.services(), {"preflight", "history", "collector", "api", "proxy"})
        isolation(c, s)
        entrance(c, s)
        s.send(2000)
        s.expect_stored("records in the history", 2000)
        c.same("records through the page's API", s.summaries(), 2000)
        c.same("details through the API", s.flows(), 403)
        freeze(c, s)
        s.send(500)
        s.expect_stored("after the collector restart", s.sent)
        s.dc("restart", "-t", "5", "history")
        s.send(500)
        s.expect_stored("after a history restart", s.sent)
        children = lambda: sh("pgrep", "-P", str(s.inspect("collector")["State"]["Pid"] or -1), ok=False).stdout.split()
        first = children()
        time.sleep(1.2)  # so that the window with the last records is over
        os.kill(int(first[0]), signal.SIGKILL)
        c.true("a killed collector is started again", until(lambda: children() not in ([], first), 10))
        time.sleep(1)
        s.send(500)
        s.expect_stored("and counts", s.sent)
        browser(c, s)

        before = s.report()["windows"]
        s.dc("down", "-t", "5")
        s.up()
        c.same("down and up keeps every record", s.stored(), s.sent)
        c.true("and the windows", s.report()["windows"] >= before)
        c.same("and the account, with a new sign-in", (s.call("GET", "/api/v1/status")[0], s.login()), (401, 200))

        # Backup of the summaries only, and a restore into an empty project that has its own accounts.
        s.dc("stop", "-t", "5", "collector", "history", "api")
        archive = s.dir + "/history.tar"
        tool = ["docker", "run", "--rm", "-i", "--network", "none", "--read-only", "--cap-drop", "ALL", "--user", "65531:65532", "--entrypoint", "tar"]
        with open(archive, "wb") as f:
            subprocess.run([*tool, "-v", f"{s.project}_history:/from:ro", "flowwatch-private/preflight:" + TAG, "-c", "-C", "/from", "."], stdout=f, check=True)
        copy = Stack(number + 10, False, c)
        copy.source = copy.env["FLOWWATCH_SOURCE"] = s.source
        copy.dc("create")
        with open(archive, "rb") as f:
            subprocess.run([*tool, "-v", f"{copy.project}_history:/to", "flowwatch-private/preflight:" + TAG, "-x", "-C", "/to"], stdin=f, check=True)
        copy.up()
        c.same("restored records", copy.stored(), s.sent)
        c.same("the restored stack knows no account", copy.login(), 401)
        content = open(archive, "rb").read()
        c.same("addresses in the stored summaries", [p for p in PRIVATE if p.encode() in content or socket.inet_aton(p if "." in p else "0.0.0.1") in content and "." in p], [])
        s.dc("start", "history", "api", "collector")
        s.send(100)
        s.expect_stored("the original goes on after the backup", s.sent)
        private(c, s)
    finally:
        if copy:
            copy.close()
        s.close()


def detail(c, number):
    s = Stack(number, True, c)
    try:
        # Storage first. --wait alone can succeed while the writer is still refused.
        s.up("maintain")
        s.up("history", "collector", "api", "proxy")
        s.dc("up", "-d")
        entrance(c, s)
        time.sleep(1)
        c.same("socket before storage is enabled", s.socket(), "absent")
        s.send(1000)
        s.expect_stored("summaries work before storage is enabled", 1000)
        c.true("storage enabled, writer listens without help", s.enable())
        c.same("socket after that", s.socket(), "present")
        isolation(c, s)  # only now does the writer stay up
        old = s.sent
        s.send(3000)
        s.expect_stored("summaries", s.sent)
        now = range(old + 1, s.sent + 1)
        s.expect_flows("details, exact and only from after enabling", span(now))

        # One account per program
        reader = lambda q: s.sql("fw_read_flows", "store_read_flows", q, ok=False)
        c.same("the reading account reads", reader("SELECT 1").stdout, "1\n")
        c.true("and cannot delete, create or open files", not any(reader(q).returncode == 0 for q in
               ("DROP DATABASE flowwatch", "CREATE USER x", "SELECT * FROM file('/etc/passwd')", "CREATE TABLE default.x (a Int8) ENGINE=Memory")))

        # Database away: summaries go on, also after a fresh start of everything else
        s.dc("stop", "-t", "10", "clickhouse")
        s.dc("stop", "-t", "5", "collector", "history", "api", "proxy")
        s.up("history", "collector", "api", "proxy")
        c.same("sign-in without the database", s.login(), 200)
        s.send(500)
        s.expect_stored("summaries without the database, after a restart", s.sent)
        c.same("details without the database", s.flows(), 503)
        s.up("maintain")
        until(lambda: s.flows() != 503, 40)
        lost = s.flows()[0][0]
        c.true("details come back; those of the outage may be lost", len(now) <= lost <= len(now) + 500, f"{lost} of {len(now) + 500}")
        s.dc("restart", "-t", "10", "writer")
        c.true("writer listens again", until(lambda: s.inspect("writer")["State"]["Health"]["Status"] == "healthy", 30))

        # Opting out deletes, also with a switch off and a bad setting, and later details start from nothing
        before = s.running()
        good = dict(s.env)
        s.env |= {"FLOWWATCH_DETAIL_STORAGE": "off", "FLOWWATCH_SUMMARY_RETENTION": "721h"}
        s.disable()
        t = time.monotonic()
        gone = until(lambda: s.socket() == "absent", 10)
        c.true("the socket is gone within 10 s after disable, whatever the settings", gone, f"{time.monotonic() - t:.1f} s")
        for change in ({"FLOWWATCH_DETAIL_STORAGE": "off"}, {"FLOWWATCH_FLOW_OUTPUT": "off"}, {"FLOWWATCH_RAW_HOURS": "48"}):
            s.env = good | change
            c.true(f"enable is refused with {change}", s.dc("run", "--rm", "-T", "enable", ok=False).returncode != 0)
            r = s.dc("run", "--rm", "-T", "--no-deps", "enable", ok=False)
            c.true("also without preflight, by the command itself", r.returncode != 0 and re.search("is not on|raw retention must be", r.stdout + r.stderr), r.stderr[-300:])
            s.env = good
            r = s.dc("run", "--rm", "-T", "--no-deps", "writer", ok=False)
            c.same("and storage is still off", "detailed storage is disabled" in r.stdout + r.stderr, True)
        c.same("none of this touched another service", {k: v for k, v in s.running().items() if k != "writer"}, {k: v for k, v in before.items() if k != "writer"})
        c.true("details are withdrawn", s.flows() in (403, 410, 503, []), s.flows())
        s.send(200)
        s.expect_stored("summaries go on after disable", s.sent)
        c.true("storage enabled again", s.enable())
        until(lambda: s.flows() == [], 20)
        c.same("nothing old returns", s.flows(), [])
        old = s.sent
        s.send(300)
        s.expect_flows("only new details", span(range(old + 1, s.sent + 1)))
        s.disable()
        s.enable()
        old = s.sent
        s.send(100)
        s.expect_flows("and again, which the browser will look for", span(range(old + 1, s.sent + 1)))
        browser(c, s)

        # Back to summaries only
        s.disable()

        def purged():
            r = s.dc("run", "--rm", "-T", "maintain", "maintain", "-once", ok=False)
            return '"purged":true' in r.stdout + r.stderr
        c.true("maintenance confirms that nothing is stored", until(purged, 30, 2))
        os.unlink(s.dir + "/secrets/store_writer")
        sh(DEPLOY + "/secrets.sh", "detail", s.dir + "/secrets")
        s.dc("up", "-d", "--force-recreate", "--no-deps", "provision")
        c.true("a replaced password is accepted", until(lambda: s.inspect("provision")["State"]["Status"] == "exited", 15) and s.inspect("provision")["State"]["ExitCode"] == 0)
        r = s.dc("run", "--rm", "-T", "--no-deps", "writer", ok=False)
        c.same("by the database as well", "detailed storage is disabled" in r.stdout + r.stderr, True)
        s.dc("up", "-d", "--wait", "--remove-orphans", detail=False)
        c.same("rollback: detail containers", s.services() & DETAIL_ONLY, set())
        c.same("rollback: switches of the collector", [x for x in s.inspect("collector")["Config"]["Env"] or [] if "FLOW_" in x or "DETAIL" in x], [])
        c.same("rollback: the database volume is still there until removed", f"{s.project}_events" in s.volumes(), True)
        s.login()
        c.same("rollback: details through the API", s.flows(), 403)
        s.send(100)
        s.detail = False
        s.expect_stored("rollback: every summary", s.sent)
        s.detail = True
        private(c, s)
    finally:
        s.close()


def gateway(c, number):
    """Hourly and daily totals in ClickHouse, which only a verified gateway gets."""
    s = Stack(number, True, c)

    def ask(query):
        return s.sql("admin", "store_admin", query).stdout.split()

    def stored():
        """Rows in the tables themselves, also those that reads hide."""
        return ask("SELECT (SELECT count() FROM flowwatch.hourly), (SELECT count() FROM flowwatch.daily)")

    def totals():
        """(flows, bytes) as readers see them: hourly, daily, and hourly of unverified exporters, which are never stored."""
        v = ask("SELECT " + ", ".join(f"(SELECT sum({x}) FROM flowwatch.live_{t})" for t in ("hourly", "daily", "unverified_hourly") for x in ("flows", "bytes")))
        return [tuple(map(int, v[i:i + 2])) for i in (0, 2, 4)]

    def expect(what, get, want):
        until(lambda: get() == want, 40, 1)
        c.same(what, get(), want)
    none = (0, 0)
    try:
        s.up("maintain")
        s.dc("up", "-d")
        until(lambda: s.services() >= {"collector", "history", "proxy", "writer"})
        s.enable()
        s.bootstrap()
        until(lambda: s.login() == 200)
        s.send(500)
        first = span(range(1, 501))
        s.expect_flows("details", first)
        time.sleep(11)  # one more maintenance run, which is when totals would be stored
        c.same("a real query is answered", ask("SELECT currentUser(), 6 * 7"), ["admin", "42"])
        c.same("totals stored without verification", stored(), ["0", "0"])
        c.same("the unverified exporter's are only calculated", totals(), [none, none, *first])

        good = dict(s.env)
        for change in ({"FLOWWATCH_DETAIL_STORAGE": "off"}, {"FLOWWATCH_FLOW_OUTPUT": "off"}):
            s.env = good | change
            r = [s.dc("run", "--rm", "-T", *skip, "verify-gateway", ok=False).returncode for skip in ([], ["--no-deps"])]
            c.same(f"verification with {change}, with and without preflight", [x != 0 for x in r], [True, True])
        s.env = good
        c.same("nothing was verified by that", ask("SELECT count() FROM flowwatch.gateways"), ["0"])

        s.dc("run", "--rm", "-T", "verify-gateway")
        expect("after verification, hourly and daily agree with the details", totals, [*first, *first, none])
        s.send(300)
        both = span(range(1, 801))
        expect("and grow with them", totals, [*both, *both, none])

        s.disable()
        c.same("disable hides the totals", totals()[:2], [none, none])
        expect("and deletes them", stored, ["0", "0"])
        s.enable()
        s.send(200)
        new = span(range(801, 1001))
        expect("after enabling again the gateway is still verified, and nothing old returns", totals, [*new, *new, none])

        s.env = good | {"FLOWWATCH_FLOW_OUTPUT": "off", "FLOWWATCH_DETAIL_STORAGE": "off", "FLOWWATCH_SUMMARY_RETENTION": "721h"}
        s.dc("run", "--rm", "-T", "unverify-gateway")
        s.env = good
        c.same("removal works with the switches off and hides the totals at once", totals(), [none, none, *new])
        expect("maintenance deletes them", stored, ["0", "0"])
        c.same("the details stay", s.flows(), new)
        s.expect_stored("and the summary history holds every record throughout", s.sent)
        private(c, s)
    finally:
        s.close()


def writer(c, number):
    """The socket between collector and writer, while the writer is frozen or killed."""
    s = Stack(number, True, c)
    try:
        s.up("maintain")
        s.dc("up", "-d")
        until(lambda: s.services() >= {"collector", "history", "proxy", "writer"})
        s.enable()
        s.bootstrap()
        until(lambda: s.login() == 200)
        for who, group, want in (("the writer's group", "65540", True), ("another group", "65532", False)):
            r = sh("docker", "run", "--rm", "--network", "none", "--user", "65532:65532", "--group-add", group, "--cap-drop", "ALL", "-v", f"{s.project}_flow-socket:/run/flow:ro",
                   "--entrypoint", "sh", "flowwatch-private/preflight:" + TAG, "-c", "test -S /run/flow/writer.sock", ok=False)
            c.same(f"{who} sees the socket", r.returncode == 0, want)
        s.send(500)
        s.expect_flows("before", span(range(1, 501)))
        sh("docker", "pause", s.name("writer"))
        s.send(2000, .02)
        time.sleep(18)
        sh("docker", "unpause", s.name("writer"))
        s.expect_flows("writer frozen for 20 s: every record once", span(range(1, s.sent + 1)))
        old = s.inspect("writer")["State"]["Pid"]
        t = threading.Timer(1.5, os.kill, (old, signal.SIGKILL))
        t.start()
        s.send(3000, .02)
        c.true("a killed writer is started again", until(lambda: s.inspect("writer")["State"]["Health"]["Status"] == "healthy" and s.inspect("writer")["State"]["Pid"] not in (0, old), 40))
        time.sleep(6)  # the collector waits up to 5 s between tries
        s.send(500)
        settled = lambda: (s.flows(), time.sleep(12), s.flows())
        until(lambda: (lambda x: x[0] == x[2])(settled()), 40)
        records, total = s.flows()[0]
        c.true("records are missing at most, never twice", 2500 < records <= s.sent and total <= sum(range(1, s.sent + 1)), f"{records} of {s.sent}")
        s.expect_stored("summaries miss nothing", s.sent)
        # Stop while a write to the writer is blocked: the collector must still end by itself and give its last counts.
        # The write gives up after 2 s, so this stops right after a short burst and without Compose, which is slower.
        sh("docker", "pause", s.name("writer"))
        try:
            s.send(1500)
            sh("docker", "stop", "-t", "10", s.name("collector"))
        finally:
            sh("docker", "unpause", s.name("writer"))
        last = [x for x in s.logs("collector").splitlines() if x.startswith("flow output: sink=")][-1]
        count = {k: int(v) for k, v in re.findall(r"(\w+)=(\d+)", last)}
        c.same("stopped with a stalled writer: exit code", s.inspect("collector")["State"]["ExitCode"], 0)
        # Each time that send starts, its template adds a record of its own.
        c.true("the last counts hold every record", 0 <= count["produced"] - s.sent <= 10 and
               count["produced"] == count["sent"] + sum(v for k, v in count.items() if k.startswith("lost_")), last)
        s.expect_stored("and the summaries too", s.sent)
        private(c, s)
    finally:
        s.close()


def overflow(c, number, with_detail=False):
    """A history that is frozen for longer than the relay may hold: the oldest windows go, and the gap is visible."""
    s = Stack(number, with_detail, c)
    try:
        s.up(*(["maintain"] if with_detail else []))
        if with_detail:
            s.dc("up", "-d")
            until(lambda: s.services() >= {"collector", "history", "proxy", "writer"})
            s.enable()
        s.bootstrap()
        until(lambda: s.login() == 200)
        s.send(500)
        s.expect_stored("before", 500)
        freeze(c, s)
        before = s.sent
        sh("docker", "pause", s.name("history"))
        try:
            t = time.monotonic()
            s.send(13800, .1)  # 690 messages in at least 70 s
            took = time.monotonic() - t
            if with_detail:
                s.expect_flows("details are complete during the freeze", span(range(1, s.sent + 1)))
            used = sh("docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", s.name("collector")).stdout.split()[0]
        finally:
            sh("docker", "unpause", s.name("history"))
        time.sleep(4)
        s.dc("stop", "-t", "10", "collector")
        r, h = s.relay(), s.report()
        stored = int(h["totals"]["records"])
        c.true(f"frozen for {took:.0f} s: the oldest windows are dropped and counted", r["dropped_full"] > 0 and balanced(r), r)
        c.same("other losses", {k: v for k, v in r.items() if k.startswith("dropped_") and k != "dropped_full" and v}, {})
        lost = s.sent - stored
        # 690 messages of 20 records. Each dropped window held what came in one second.
        per = (s.sent - before) / took
        c.true("records are missing only from dropped windows", 0 < lost <= (r["dropped_full"] + 2) * per * 1.3, f"{lost} of {s.sent}, {r['dropped_full']} windows")
        gaps = s.gaps()
        c.true("the history shows a gap of that length, not zeros", any(abs(g - r["dropped_full"]) < 1.5 for g in gaps), gaps)
        c.true("collector memory", float(re.match(r"[\d.]+", used)[0]) < 32 and "MiB" in used, used)
        sh("docker", "start", s.name("collector"))
        time.sleep(1)
        s.send(200)
        s.expect_stored("new records arrive, and nothing old is replayed", stored + 200)
        private(c, s)
    finally:
        s.close()


SCENARIOS = {"settings": (settings, 0), "summary": (summary, 1), "detail": (detail, 2), "gateway": (gateway, 7), "writer": (writer, 6), "overflow": (overflow, 3),
             "overflow-detail": (lambda c, n: overflow(c, n, True), 4)}


def main():
    global TAG, BROWSER, QUIET
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("scenario", nargs="*", help="default: all, side by side")
    p.add_argument("--build", action="store_true", help="build the images first")
    p.add_argument("--browser", action="store_true", help="also run browser.js, which needs Node and Playwright")
    a = p.parse_args()
    if os.geteuid():
        p.error("run this as root: it makes files for several users and looks at the containers' processes")
    chosen = a.scenario or list(SCENARIOS)
    if set(chosen) - set(SCENARIOS):
        p.error("unknown scenario")
    if len(set(chosen)) < len(chosen):
        p.error("a scenario is named twice")  # both would use the same project
    if "settings" in chosen:
        try:
            helpers()
        except RuntimeError as e:
            p.error(str(e))
    TAG, BROWSER = os.environ.get("FLOWWATCH_TAG", "local"), a.browser
    if a.build:
        s = Stack(9, True, Checks("build"))
        proxy = [f"--build-arg=GOPROXY={os.environ['GOPROXY']}"] if os.environ.get("GOPROXY") else []
        s.dc("--profile", "tools", "build", *proxy)
        shutil.rmtree(s.dir)
    QUIET = {name: threading.Event() for name in chosen}  # set once a scenario leaves Docker alone
    results = {name: Checks(name) for name in chosen}
    if "settings" in chosen:
        results["settings"].guard(lambda: intercepted(results["settings"]))

    def one(name):
        c = results[name]
        try:
            c.guard(lambda: SCENARIOS[name][0](c, SCENARIOS[name][1]))
        finally:
            QUIET[name].set()
    threads = [threading.Thread(target=one, args=(x,)) for x in chosen]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    for c in results.values():
        print(f"{c.name}: {c.count - c.failed} of {c.count} checks passed" + "".join(f"; NOT RUN: {x}" for x in c.skipped))
    for name in SCENARIOS:
        if name not in chosen:
            print(f"{name}: NOT RUN")
    sys.exit(any(c.failed for c in results.values()))


if __name__ == "__main__":
    main()
