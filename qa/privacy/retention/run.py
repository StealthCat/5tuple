#!/usr/bin/env python3
"""Expiry, and losing access while the private stack recovers. Synthetic data on loopback. See README.md.

sudo python3 qa/privacy/retention/run.py [--build] [--hour] [access-summary access-detail summary second detail]

Uses the stack helper of deploy/tests/run.py. Every scenario has its own project, volumes, accounts and secrets, and removes them.
Exit code: 1 if a check failed, 2 if the only trouble is unsafe results that have tickets, 0 if neither.
"""
import argparse
import base64
import copy
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import threading
import time
from datetime import datetime, timedelta, timezone

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "..")
sys.path.insert(0, os.path.join(ROOT, "deploy", "tests"))
import evidence  # noqa: E402
import run as base  # noqa: E402
from run import sh, until  # noqa: E402

UTC = timezone.utc
OLD, KEPT, EDGE = 7000000000000001, 90000000000000007, 300000000000000003  # record counts that are easy to recognize
CHANGED = "synthetic-changed-0001"
RECOVERY = 45  # the ticket of the recovery procedure, which does not exist yet


class Checks(base.Checks):
    def __init__(self, name):
        super().__init__(name)
        self.open = []

    def unsafe(self, ticket, what, got, seen, *required):
        """A confirmed unsafe result that has a ticket. Never counted as passed.

        Only exactly the outcome that was seen before is accepted as the known one. Anything else fails: an error, a timeout,
        and also the required result, so that the fix turns this into a normal check.
        """
        if got == seen:
            kind = "UNMET " if ticket == RECOVERY else "DEFECT"
            self.open.append((kind, ticket))
            print(f"{kind} #{ticket} {self.name} {time.monotonic() - self.start:5.1f}s {what}: observed {got!r}, required {' or '.join(map(repr, required))}", flush=True)
        elif got in required:
            self.true(f"#{ticket} {what}: has the required result now, so make this a normal check", False, got)
        else:
            self.true(f"#{ticket} {what}", False, got, f"neither the known result {seen!r} nor the required {' or '.join(map(repr, required))}")


class Stack(base.Stack):
    passwords = {"admin": base.PASSWORD}

    def begin(self):
        if self.detail:
            self.up("maintain")
            self.up("history", "collector", "api", "proxy")
            self.dc("up", "-d")
            self.enable()
        else:
            self.up()
        if self.bootstrap().returncode:
            raise RuntimeError("no first account")
        return self.sign("admin")

    def request(self, cookie, method, path, body=None):
        """As one of several signed-in people, who may ask at the same time. So each request has its own copy of the cookie."""
        one = copy.copy(self)
        one.cookie = cookie
        return one.call(method, path, body, raw=True)

    def ask(self, cookie, method, path, body=None):
        return self.request(cookie, method, path, body)[:2]

    def sign(self, name, password=None):
        """A session cookie, or the status of the refusal. Waits when the sign-in limit is reached."""
        for _ in range(8):
            status, _, headers = self.request(None, "POST", "/api/session", {"name": name, "password": password or self.passwords[name]})
            if status != 429:
                return headers["Set-Cookie"].split(";")[0] if status == 200 else status
            time.sleep(min(int(headers["Retry-After"]), 20))
        raise RuntimeError("sign-in stays limited")

    def account(self, admin, name, role):
        self.passwords[name] = f"synthetic-{name}-password"
        status, body = self.ask(admin, "POST", "/api/accounts", {"name": name, "password": self.passwords[name], "role": role})
        if status != 201:
            raise RuntimeError(f"account: {status}")
        return json.loads(body)["id"], self.sign(name)

    def body(self, op, back=50, **more):
        now = datetime.now(UTC)
        span = {k: (now + timedelta(minutes=m)).strftime("%Y-%m-%dT%H:%M:00Z") for k, m in (("from_utc", -back), ("to_utc", 2))}
        extra = {"windows": {}, "flows": {"limit": 5}, "rankings": {"dimension": "protocol", "order_by": "bytes", "limit": 20}}
        return {"range": span} | extra[op] | more

    def read(self, cookie, op, body=None):
        """The status and what the answer holds, see evidence.judge."""
        return evidence.judge(op, *self.ask(cookie, "POST", f"/api/v1/{op}/query", body or self.body(op)))

    def found(self, cookie, op, body, value):
        """A value from an answer with data, otherwise the status and what is wrong."""
        status, data = self.ask(cookie, "POST", f"/api/v1/{op}/query", body)
        verdict = evidence.judge(op, status, data)
        return value(json.loads(data)) if verdict == (200, "data") else verdict

    def total(self, cookie, back):
        return self.found(cookie, "windows", self.body("windows", back), lambda x: int(x["totals"]["counts"]["records"]))

    def withdrawn(self, cookie):
        """Which of the two seeded windows the summaries hold."""
        n = self.total(cookie, 400)
        return n if isinstance(n, tuple) else (200, {KEPT: "kept", OLD: "withdrawn", OLD + KEPT: "kept and withdrawn"}.get(n, "something else"))

    def protocols(self, cookie):
        return self.found(cookie, "rankings", self.body("rankings", 420), lambda x: sorted(i["key"] for i in x["items"]))

    def path(self, volume, *names):
        return os.path.join(sh("docker", "volume", "inspect", "-f", "{{.Mountpoint}}", f"{self.project}_{volume}").stdout.strip(), *names)

    def history(self, *args, **kw):
        """The history program on the real volume, next to the running one."""
        return sh("docker", "run", "--rm", "-i", "--network", "none", "--cap-drop", "ALL", "--user", "65531:65532", "-v", f"{self.project}_history:/var/lib/flowwatch",
                  "--entrypoint", "/flowwatch-history", "flowwatch-private/history:" + base.TAG, *args[:1], "-db", base.HISTORY, *args[1:], **kw)

    def seed(self, *windows):
        names = ("datagrams", "rejected", "invalid", "missing_template", "templates", "options", "records", "ipv4", "ipv6", "vlan", "interfaces", "sampling", "octets")
        lines = [json.dumps({"schema": 1, "end_utc": end.strftime("%Y-%m-%dT%H:%M:%S.%fZ"), "seconds": 1} | dict.fromkeys(names, 0) | {"datagrams": 1, "records": n}) for end, n in windows]
        r = self.history("ingest", "-source", self.source, "-retain", self.env["FLOWWATCH_SUMMARY_RETENTION"], input="\n".join(lines) + "\n")
        return dict(x.split("=") for x in r.stderr.split()[-4:] if "=" in x)

    def rows(self):
        """Seeded windows that are in the file, also those that reads hide."""
        db = sqlite3.connect(f"file:{self.path('history', 'history.db')}?mode=ro", uri=True, timeout=10)
        try:
            return {int(x.split()[6]) for (x,) in db.execute("SELECT counts FROM windows")} & {OLD, KEPT, EDGE}
        finally:
            db.close()

    def retain(self, value):
        self.env["FLOWWATCH_SUMMARY_RETENTION"] = value
        self.up()
        return self.sign("admin")

    def archive(self, file, restore=False):
        """As in deploy/README.md."""
        side, flag = ("/to", "-x") if restore else ("/from", "-c")
        cmd = ["docker", "run", "--rm", "-i", "--network", "none", "--read-only", "--cap-drop", "ALL", "--user", "65531:65532", "--entrypoint", "tar",
               "-v", f"{self.project}_history:{side}" + ("" if restore else ":ro"), "flowwatch-private/preflight:" + base.TAG, flag, "-C", side]
        with open(file, "rb" if restore else "wb") as f:
            subprocess.run(cmd if restore else [*cmd, "."], check=True, timeout=60, **{"stdin" if restore else "stdout": f})

    def admin_sql(self, query):
        return self.sql("admin", "store_admin", query).stdout.strip()


def forms(value):
    return {value, base64.b64encode(value.encode()).decode().rstrip("=")[:-1], value.encode().hex()}


def markers(c, s, sent):
    """Searches logs and volumes for made-up input. Planted copies show that the search can find it."""
    volumes = ("history", "accounts") + (("events",) if s.detail else ())
    hits = lambda texts: sorted({k for text in texts for k, v in sent.items() if any(x in text for x in forms(v))})
    c.same("made-up input in logs", hits([s.logs()]), [])
    search = lambda: {v: hits(evidence.texts(s.path(v), vanishing=v == "events")) for v in volumes}
    c.same("made-up input in volumes", search(), dict.fromkeys(volumes, []))
    secret = [*s.passwords.values(), CHANGED, *base.PRIVATE, s.source]
    c.same("passwords, addresses or the source alias in logs", sum(x in s.logs() for x in secret), 0)
    first, plant = list(sent)[0], dict(zip(volumes, list(sent)[1:]))  # another one in each volume
    sh("docker", "exec", s.name("proxy"), "sh", "-c", f"echo {sent[first]} > /proc/1/fd/2")
    for volume, key in plant.items():
        with open(s.path(volume, "planted"), "w") as f:
            f.write(base64.b64encode(sent[key].encode()).decode())
    until(lambda: hits([s.logs()]), 5)
    c.same("control: planted copies are found in the logs and in every volume", (hits([s.logs()]), search()), ([first], {v: [k] for v, k in plant.items()}))
    for volume in volumes:
        os.unlink(s.path(volume, "planted"))


def access(c, number, detail):
    """Access ends while storage, the API or the accounts file is away or coming back."""
    s = Stack(number, detail, c)
    try:
        admin = s.begin()
        s.send(400)
        s.expect_stored("summaries", 400)
        people = {n: s.account(admin, n, r) for n, r in (("viewer", "viewer"), ("out", "admin"), ("disabled", "admin"), ("demoted", "admin"), ("reset", "admin"), ("deleted", "admin"), ("late", "admin"), ("gone", "viewer"))}
        change = lambda name, **body: s.ask(admin, "PATCH", "/api/accounts/" + people[name][0], body)[0] == 200
        delete = lambda name: s.ask(admin, "DELETE", "/api/accounts/" + people[name][0])[0] == 204
        if detail:
            until(lambda: s.read(admin, "flows")[1] == "data", 40, .5)
        sent = {k: f"zq{k}{os.urandom(5).hex()}" for k in ("label", "field", "name")} | {"address": "198.51.100.177"}

        def waiting(cookie, op, hold, free, act):
            """(the answer waited and came after the change, its status, whether it holds data)"""
            box = {}
            hold()
            try:
                t = threading.Thread(target=lambda: box.update(r=s.read(cookie, op), at=time.monotonic()))
                t.start()
                time.sleep(.7)
                blocked, done, at = t.is_alive(), act(), time.monotonic()
            finally:
                free()
            t.join(20)
            return blocked and done and box["at"] > at, *box["r"]

        def lock():
            s.lock = sqlite3.connect(s.path("history", "history.db"), isolation_level=None, check_same_thread=False, timeout=10)
            s.lock.execute("BEGIN EXCLUSIVE")

        def unlock():
            s.lock.execute("ROLLBACK")
            s.lock.close()
        if detail:
            stall = "flows", lambda: sh("docker", "pause", s.name("clickhouse")), lambda: sh("docker", "unpause", s.name("clickhouse"))
        else:
            stall = "windows", lock, unlock
        what = "database stalled" if detail else "history locked"
        c.same(f"{what}, control: the late answer has data", waiting(admin, *stall, lambda: True), (True, 200, "data"))
        for name, act in (("out", lambda: s.ask(people["out"][1], "DELETE", "/api/session")[0] == 204), ("disabled", lambda: change("disabled", disabled=True)),
                          ("demoted", lambda: change("demoted", role="viewer")), ("reset", lambda: change("reset", password=CHANGED)), ("deleted", lambda: delete("deleted"))):
            c.same(f"{what}, {name} meanwhile: the late answer", waiting(people[name][1], *stall, act), (True, 401, "refused"))
        if detail:
            c.same("history locked, viewer deleted meanwhile: the late answer", waiting(people["gone"][1], "windows", lock, unlock, lambda: delete("gone")), (True, 401, "refused"))
        ended, viewer, late = people["deleted"][1], people["viewer"][1], people["late"][1]

        if detail:
            refused = lambda status: (status, "refused")
            everyone = (None, ended, viewer, admin)
            s.dc("stop", "-t", "10", "clickhouse")
            c.same("database away: details for nobody, an ended session, a viewer, an admin", [s.read(x, "flows") for x in everyone], [*map(refused, (401, 401, 403, 503))])
            c.same("database away: summaries", [s.read(x, "windows") for x in everyone], [refused(401), refused(401), (200, "data"), (200, "data")])
            for address in (sent["address"], sent["label"] + ".invalid"):
                s.read(admin, "flows", s.body("flows", filter={"address": [address]}))
            seen, stop = {"nobody": [], "ended": [], "viewer": [], "late": []}, threading.Event()

            def poll():
                while not stop.is_set():
                    for name, cookie in (("nobody", None), ("ended", ended), ("viewer", viewer), ("late", late)):
                        at = time.monotonic()
                        seen[name].append((at, *s.read(cookie, "flows")))
                    time.sleep(.05)
            t = threading.Thread(target=poll)
            t.start()
            try:
                s.dc("start", "clickhouse")
                until(lambda: any(x[1] == 200 for x in seen["late"]), 60, .1)
                done = change("late", disabled=True)
                cut = time.monotonic()
                time.sleep(3)
            finally:
                stop.set()
                t.join()
            kinds = lambda name, since=0: {x[1:] for x in seen[name] if x[0] > since}
            c.same("database coming back: nobody, ended, viewer", [kinds(x) for x in ("nobody", "ended", "viewer")], [{refused(401)}, {refused(401)}, {refused(403)}])
            c.same("database coming back: an admin has data, and none once disabled", (done, (200, "data") in kinds("late"), kinds("late", cut)), (True, True, {refused(401)}))
            c.same("database coming back: and no other answer", kinds("late") - {(200, "data"), refused(401), refused(503), refused(504)}, set())

            page = s.body("flows")
            link = json.loads(s.ask(admin, "POST", "/api/v1/flows/query", page)[1])["next_cursor"]
            c.same("control: the next page", s.read(admin, "flows", page | {"cursor": link}), (200, "data"))
            c.same("disable works while the database is there", s.disable().returncode, 0)
            c.same("then the next page, and a new query", (s.read(admin, "flows", page | {"cursor": link}), s.read(admin, "flows")), (refused(410), (200, "empty")))

            def again():
                s.enable()
                s.send(50)
                until(lambda: s.read(admin, "flows")[1] == "data", 40, .5)
                return s.read(admin, "flows")
            c.same("details are enabled again", again(), (200, "data"))

            # Nothing here waits for an answer with data, so that a fix shows as such.
            s.dc("stop", "-t", "10", "clickhouse")
            c.true("database away: disable fails and says so", s.dc("run", "--rm", "-T", "--no-deps", "disable", ok=False).returncode != 0)
            s.dc("start", "clickhouse")
            ready = until(lambda: s.sql("fw_read_flows", "store_read_flows", "SELECT 1", ok=False).stdout.strip() == "1", 60, .2)
            c.true("the database answers the API's own account again", ready)
            answers, end = [], time.monotonic() + 8  # the API reconnected within 2 s in the outage above
            while time.monotonic() < end:
                answers.append(s.read(admin, "flows"))
                time.sleep(.1)
            known = (200, "data"), (200, "empty"), refused(503)
            result, odd = evidence.outcome(answers, *known)
            c.same(f"each of {len(answers)} answers meanwhile is one that the check knows", odd, [])
            c.unsafe(171, "details after the database returns, when disable failed while it was away", result, *known)
            c.same("disable once more", s.disable().returncode, 0)
            c.same("and the details are gone", s.read(admin, "flows"), (200, "empty"))
            c.same("control: the API does reach the database, once details are enabled", again(), (200, "data"))
        else:
            c.same("another admin is disabled", change("late", disabled=True), True)

        # The accounts file, as a repair or a full disk could leave it
        op, file = "flows" if detail else "windows", s.path("accounts", "accounts.json")
        with open(file, "rb") as f:
            good = f.read()
        owner = os.stat(file)

        def put(data, mode=0o600):
            with open(file + ".new", "wb") as f:
                f.write(data)
            os.chown(file + ".new", owner.st_uid, owner.st_gid)
            os.chmod(file + ".new", mode)
            os.rename(file + ".new", file)
        look = lambda: {s.read(admin, op), s.read(viewer, "windows"), evidence.judge(None, *s.ask(admin, "GET", "/api/accounts"))}
        for how, data, mode, want in (("cut off", good[:len(good) // 2], 0o600, 503), ("empty", b"", 0o600, 503), ("readable by others", good, 0o644, 503), ("without accounts", b'{"version":1,"accounts":[]}', 0o600, 401)):
            put(data, mode)
            c.same(f"accounts file {how}", look(), {(want, "refused")})
        os.unlink(file)
        c.same("accounts file missing", look(), {(401, "refused")})
        put(good)
        c.same("accounts file back", s.read(admin, op), (200, "data"))
        last = s.account(admin, "last", "admin")
        with open(file, "rb") as f:
            older = f.read()
        c.same("one more admin is deleted", (s.ask(admin, "DELETE", "/api/accounts/" + last[0])[0], s.read(last[1], op)), (204, (401, "refused")))
        put(older)
        c.unsafe(172, "a deleted admin's session, after an older accounts file is put back under a running API", s.read(last[1], op), (200, "data"), (401, "refused"))
        s.dc("restart", "-t", "5", "api")
        until(lambda: s.read(None, op)[0] == 401)
        c.same("an API restart ends it, and every other session", {s.read(x, op) for x in (last[1], admin, viewer)}, {(401, "refused")})
        back = s.sign("last")
        c.unsafe(RECOVERY, "sign-in of a deleted admin with an older accounts file", back if isinstance(back, int) else "signed in", "signed in", 401)

        # The API dies
        admin, seen, stop = s.sign("admin"), [], threading.Event()

        def watch():
            while not stop.is_set():
                seen.append(s.read(admin, op))
                time.sleep(.03)
        t = threading.Thread(target=watch)
        t.start()
        try:
            time.sleep(.5)
            sh("docker", "kill", s.name("api"))
            time.sleep(1)
            s.dc("start", "api")
            until(lambda: seen[-1][0] == 401, 20)
            time.sleep(1)
        finally:
            stop.set()
            t.join()
        first = next(i for i, x in enumerate(seen) if x[0] != 200)
        c.same("API killed: data before, none after, and it ends signed out", ({*seen[:first]}, {*seen[first:]} - {(502, "proxy page"), (504, "proxy page"), (503, "refused")}, seen[-1]), ({(200, "data")}, {(401, "refused")}, (401, "refused")))

        s.ask(None, "POST", "/api/session", {"name": sent["name"], "password": sent["label"]})
        s.ask(None, "POST", "/api/session", {"name": sent["name"], "password": sent["label"], sent["field"]: 1})
        markers(c, s, sent)
    finally:
        s.close()


def summary(c, number):
    """Shorter and longer retention of summaries, replays, and an older backup."""
    s, copies = Stack(number, False, c), []
    s.env["FLOWWATCH_SUMMARY_RETENTION"] = "24h"
    try:
        admin, now = s.begin(), datetime.now(UTC)
        old = now - timedelta(hours=5)
        s.seed((old, OLD), (now - timedelta(minutes=45), KEPT))
        c.same("24 h: both windows are readable", s.total(admin, 400), OLD + KEPT)
        file = s.dir + "/history.tar"
        s.dc("stop", "-t", "5", "collector", "history", "api")
        s.archive(file)
        admin = s.retain("1h")
        with open(s.path("history", "history.db"), "rb") as f:
            c.same("1 h: the older one is gone from reads, rows and file", (s.total(admin, 400), s.rows(), str(OLD).encode() in f.read()), (KEPT, {KEPT}, False))
        admin = s.retain("24h")
        c.same("24 h again: a replay is refused", s.seed((old, OLD)), {"lines": "1", "stored": "0", "expired": "1"})
        c.same("and nothing returns", (s.total(admin, 400), s.rows()), (KEPT, {KEPT}))

        def copy(add, retain):
            k = Stack(number + add, False, c)
            copies.append(k)
            k.source = k.env["FLOWWATCH_SOURCE"] = s.source
            k.env["FLOWWATCH_SUMMARY_RETENTION"] = retain
            k.dc("create")
            k.archive(file, restore=True)
            return k
        k = copy(1, "1h")
        k.dc("up", "-d", "--no-deps", "api", "proxy")
        k.bootstrap()
        until(lambda: k.read(None, "windows")[0] == 401)
        c.unsafe(173, "restored with 1 h, and the API started without the history service: readable windows", k.withdrawn(k.sign("admin")), (200, "kept and withdrawn"), (200, "kept"), (503, "refused"))
        c.same("the original's session on the restored stack", k.read(admin, "windows"), (401, "refused"))
        k.up()
        c.same("restored with 1 h and started as documented", (k.total(k.sign("admin"), 400), k.rows()), (KEPT, {KEPT}))
        k = copy(2, "24h")
        k.up()
        k.bootstrap()
        c.unsafe(RECOVERY, "a backup from before a shorter retention, restored with a longer one: readable windows", k.withdrawn(k.sign("admin")), (200, "kept and withdrawn"), (200, "kept"))
    finally:
        for k in copies:
            k.close()
        s.close()


def boundary(c, seen, early, late):
    before, after, under_way = evidence.around(seen)
    c.same(f"readable until it expires and never afterwards, {len(before)} answers before, {len(after)} after, {len(under_way)} under way", evidence.expiry(seen, early, late), [])


def second(c, number):
    """One summary window around the second in which it expires, while cleanup is stopped."""
    s = Stack(number, False, c)
    s.env["FLOWWATCH_SUMMARY_RETENTION"] = "1h"
    try:
        admin = s.begin()
        expires = datetime.now(UTC) + timedelta(seconds=150)  # cleanup is two minutes early, so it must be stopped before
        end = expires - timedelta(hours=1)
        s.seed((datetime.now(UTC) - timedelta(minutes=40), KEPT), (end, EDGE))
        sh("docker", "pause", s.name("history"))
        seen, left = [], lambda: (expires - datetime.now(UTC)).total_seconds()
        try:
            time.sleep(max(0, left() - 5))
            while left() > -5:
                asked = left()
                seen.append((asked, s.total(admin, 70), left()))
                time.sleep(.02)
            boundary(c, seen, KEPT + EDGE, KEPT)
            c.same("although cleanup is stopped and the row is stored", EDGE in s.rows(), True)
            c.same("the program's own check reports it", s.history("check", ok=False).returncode, 1)
        finally:
            sh("docker", "unpause", s.name("history"))
        s.dc("restart", "-t", "5", "history")
        until(lambda: EDGE not in s.rows(), 20)
        with open(s.path("history", "history.db"), "rb") as f:
            c.same("cleanup after the restart removes the row and its bytes", (s.rows(), str(EDGE).encode() in f.read()), ({KEPT}, False))
        c.same("a replay is refused", s.seed((end, EDGE)), {"lines": "1", "stored": "0", "expired": "1"})
    finally:
        s.close()


def detail(c, number):
    """Shorter and longer retention of flow records, while cleanup is stopped. Older rows are copies of real ones that the database administrator moves back."""
    s = Stack(number, True, c)

    def hours(n):
        s.env["FLOWWATCH_RAW_HOURS"] = str(n)
        s.dc("run", "--rm", "-T", "--no-deps", "enable")
    try:
        admin = s.begin()
        s.send(20)
        until(lambda: s.read(admin, "flows")[1] == "data", 40, .5)
        s.dc("stop", "-t", "5", "maintain")
        s.admin_sql("INSERT INTO flowwatch.policy SELECT revision + 1, enabled, now64(3, 'UTC') - INTERVAL 23 HOUR, now64(3, 'UTC') - INTERVAL 1 SECOND, 24, hourly_days, daily_days FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
        for h in (1, 3, 5):  # the protocol number tells the age
            s.admin_sql(f"INSERT INTO flowwatch.events SELECT * REPLACE (sequence + {h}000 AS sequence, {h} AS protocol, observed_at - INTERVAL {h} HOUR AS observed_at, "
                        f"hour - INTERVAL {h} HOUR AS hour, hour - INTERVAL {h} HOUR + INTERVAL 24 HOUR AS expires_at) FROM flowwatch.events WHERE protocol = 6")
        stored = lambda: s.admin_sql("SELECT arraySort(groupUniqArray(protocol)) FROM flowwatch.events")
        c.same("24 h: rows of every age are readable", s.protocols(admin), [1, 3, 5, 6])
        hours(2)
        c.same("2 h: hidden at once from the API and its database account, although still stored",
               (s.protocols(admin), s.sql("fw_read_flows", "store_read_flows", "SELECT arraySort(groupUniqArray(protocol)) FROM flowwatch.live_flows").stdout.strip(), stored()), ([1, 6], "[1,6]", "[1,3,5,6]"))
        status, data = s.ask(admin, "GET", "/api/v1/status")
        c.unsafe(173, "detail retention that the status reports, in seconds", (status, json.loads(data)["retention"]["detail_seconds"] if status == 200 else None), (200, 86400), (200, 7200))
        s.dc("stop", "-t", "10", "clickhouse")
        s.dc("up", "-d", "--wait", "--no-deps", "clickhouse")
        until(lambda: isinstance(s.protocols(admin), list), 40)
        c.same("the same after a database restart", (s.protocols(admin), stored()), ([1, 6], "[1,3,5,6]"))
        hours(24)
        c.same("24 h again brings nothing back", s.protocols(admin), [1, 6])
        s.dc("start", "maintain")
        until(lambda: stored() == "[1,6]", 60, 1)
        c.same("cleanup deletes the rows", stored(), "[1,6]")

        now = datetime.now(UTC)
        end = now.replace(minute=0, second=0, microsecond=0) + timedelta(hours=1)
        left = lambda: (end - datetime.now(UTC)).total_seconds()
        if not HOUR or left() > 900:
            return c.skip("the end of an hour, when records really expire: start with --hour in the last ten minutes of one")
        hours(2)
        s.dc("stop", "-t", "5", "maintain")
        time.sleep(max(0, left() - 5))
        seen = []
        while left() > -5:
            asked = left()
            seen.append((asked, s.protocols(admin), left()))
            time.sleep(.02)
        # The database compares whole seconds of its own clock.
        boundary(c, seen, [1, 6], [6])
        c.same("although cleanup is stopped and the rows are stored", stored(), "[1,6]")
    finally:
        s.close()


SCENARIOS = {"access-summary": lambda c: access(c, 41, False), "access-detail": lambda c: access(c, 42, True), "summary": lambda c: summary(c, 43), "second": lambda c: second(c, 46), "detail": lambda c: detail(c, 47)}


def main():
    global HOUR
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("scenario", nargs="*", help="default: all, side by side")
    p.add_argument("--build", action="store_true", help="build the images first")
    p.add_argument("--hour", action="store_true", help="also wait for the end of the hour, at most 15 minutes")
    a = p.parse_args()
    if os.geteuid():
        p.error("run this as root: it reads the volumes of its own stacks")
    chosen = a.scenario or list(SCENARIOS)
    if set(chosen) - set(SCENARIOS):
        p.error("unknown scenario")
    base.TAG, HOUR = os.environ.get("FLOWWATCH_TAG", "local"), a.hour
    if a.build:
        s = Stack(40, True, Checks("build"))
        proxy = [f"--build-arg=GOPROXY={os.environ['GOPROXY']}"] if os.environ.get("GOPROXY") else []
        try:
            s.dc("--profile", "tools", "build", *proxy, timeout=900)
        finally:
            shutil.rmtree(s.dir)
    results = [Checks(name) for name in chosen]
    threads = [threading.Thread(target=c.guard, args=(lambda c=c: SCENARIOS[c.name](c),)) for c in results]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    for c in results:
        print(f"{c.name}: {c.count - c.failed} of {c.count} checks passed" + "".join(f"; {kind.strip()} #{ticket}" for kind, ticket in c.open) + "".join(f"; NOT RUN: {x}" for x in c.skipped))
    for name in SCENARIOS:
        if name not in chosen:
            print(f"{name}: NOT RUN")
    sys.exit(1 if any(c.failed for c in results) else 2 if any(c.open for c in results) else 0)


if __name__ == "__main__":
    main()
