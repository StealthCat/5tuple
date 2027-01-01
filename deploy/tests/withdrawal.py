#!/usr/bin/env python3
"""A withdrawal of details must hold through an outage, restarts and a damaged record. Synthetic data only.

Separate from run.py, whose helpers it uses. Every case has its own projects, volumes and addresses, and removes them.
See README.md for what it needs."""
import argparse
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor, wait

import run
from run import DETAIL_ONLY, Checks, sh, span, until

RECORD = "/var/lib/flowwatch-detail"
ROWS = "SELECT sum(rows) FROM system.parts WHERE active AND database = 'flowwatch' AND table IN ('incoming', 'checking', 'events', 'conflicts', 'hourly', 'daily')"
OLD_API = PLANT = None
SENT_AFTER = " + ".join(f"(SELECT count() FROM flowwatch.{t} WHERE ifNull(bytes_delta, bytes_total) > %d)" for t in ("incoming", "checking", "events"))
KEPT, GONE = "database back, nothing deleted yet: no new record is stored, in any observation", "and stays deleted, in any observation"
# A planted fault has its own addresses, and must make exactly this check fail, for this reason.
PLANTS = {"grant": (31, KEPT, "'rose': True"), "write": (32, GONE, "'rose': True"), "missing": (33, KEPT, "'missing': [1-9]"), "unstable": (34, "stopped by RuntimeError", "no stable number")}
STACKS = []


def stable(read, seconds=40, pause=4):
    """A number that was read three times in a row. An answer that is missing is not a number, and no result is better than a wrong one."""
    seen, end = [], time.monotonic() + seconds
    while time.monotonic() < end:
        seen.append(read())
        if len(seen) > 2 and seen[-1] is not None and seen[-1] == seen[-2] == seen[-3]:
            return seen[-1]
        time.sleep(pause)
    raise RuntimeError(f"no stable number of rows: {seen}")


def storage(samples, before):
    """What observations of (all rows, rows sent after the withdrawal) show. None is an observation that failed, which proves nothing."""
    real = [x for x in samples if x is not None]
    rows = [before] + [x[0] for x in real]
    return {"missing": len(samples) - len(real), "rose": any(b > a for a, b in zip(rows, rows[1:])), "new rows": max((x[1] for x in real), default=None)}


CLEAN = {"missing": 0, "rose": False, "new rows": 0}


class Stack(run.Stack):
    def __init__(self, number, detail, checks):
        super().__init__(number, detail, checks)
        self.extra = []
        STACKS.append(self)

    def dc(self, *cmd, detail=None, **kw):
        if self.detail if detail is None else detail:
            cmd = [x for f in self.extra for x in ("-f", f)] + list(cmd)
        return super().dc(*cmd, detail=detail, **kw)

    def override(self, name, services):
        """A further Compose file for the commands that follow."""
        path = f"{self.dir}/{name}.json"
        with open(path, "w") as f:
            json.dump({"services": services}, f)
        return path

    def helper(self, script, user="65533:65533", ro=True, **kw):
        """Looks at the record from outside. It is mounted elsewhere, and is not the working directory: that would change the owner of an empty volume."""
        return sh("docker", "run", "--rm", "-i", "--network", "none", "--read-only", "--cap-drop", "ALL", "--user", user,
                  "-v", f"{self.project}_detail-record:/record" + (":ro" if ro else ""), "--entrypoint", "sh",
                  "flowwatch-private/preflight:" + run.TAG, "-c", "cd /record && " + script, phase="record helper", **kw)

    def record(self):
        try:
            return json.loads(self.helper("cat detail.json", ok=False).stdout)
        except ValueError:
            return {}

    def put(self, text, mode="0644"):
        self.helper(f"umask 077; cat > .test && chmod {mode} .test && mv -f .test detail.json", ro=False, input=text)

    def rows(self):
        """All activity in the tables themselves, hidden rows too."""
        r = self.sql("admin", "store_admin", ROWS, ok=False)
        return int(r.stdout) if r.returncode == 0 else None

    def plant(self, number):
        """A planted fault: a row that no writer stored. It must get in, or the control would prove nothing."""
        self.sql("admin", "store_admin", "INSERT INTO flowwatch.incoming (exporter_id, observed_at, hour, expires_at, bytes_delta) "
                 f"SELECT generateUUIDv4(), now(), toStartOfHour(now()), toStartOfHour(now()) + INTERVAL 24 HOUR, {number}")

    def observe(self, last):
        """All rows, and those of records after the last one given. Each record has its own number of bytes. None without a real answer."""
        r = self.sql("admin", "store_admin", f"SELECT ({ROWS}), " + SENT_AFTER.replace("%d", str(last)), ok=False)
        return tuple(map(int, r.stdout.split())) if r.returncode == 0 else None

    def settled(self):
        """The number of rows once maintenance has moved them all."""
        return stable(self.rows)

    def refused(self):
        """The agreed answer while details are configured and blocked. Anything else, such as a lost session, is no proof."""
        return self.flows() == 503

    def command(self, name, *skip, **kw):
        return self.dc("run", "--rm", "-T", *skip, name, ok=False, **kw)

    def withdraw(self, *args, **kw):
        """Exit code, error text, and the report that disable prints for the operator."""
        r = self.dc("run", "--rm", "-T", "disable", *args, ok=False, **kw)
        found = [x for x in r.stderr.splitlines() if x.startswith('{"') and '"withdrawal":' in x]
        return r.returncode, r.stderr, json.loads(found[-1])["withdrawal"] if found else {}

    def database(self, up):
        if up:
            self.dc("start", "clickhouse")
            if not until(lambda: self.rows() is not None, 60):
                raise RuntimeError("the database did not come back")
        else:
            self.dc("stop", "-t", "10", "clickhouse")

    def fresh(self, what, count=100):
        """Exactly the records sent now are readable, and none from before."""
        first = self.sent + 1
        self.send(count)
        self.expect_flows(what, span(range(first, self.sent + 1)))

    def begin(self):
        """Running with details enabled and some stored."""
        self.up("maintain")
        self.dc("up", "-d")
        if not self.enable():
            raise RuntimeError("the writer does not listen after enable")
        self.bootstrap()
        until(lambda: self.login() == 200)
        self.fresh("positive control: details are readable", 200)


def evidence(c, number):
    """The judgements themselves, without Docker: each kind of bad evidence must be refused."""
    def refuses(seen):
        seen = iter(seen)
        try:
            return f"accepted {stable(lambda: next(seen, None), .05, .001)}"
        except RuntimeError:
            return "refused"
    c.same("a stable number, also after a missing answer", stable(iter([None, 7, 200, 200, 200]).__next__, 5, 0), 200)
    c.same("no answer at all", refuses([]), "refused")
    c.same("a number that keeps changing", refuses(x for x in range(10**6)), "refused")
    c.same("two equal numbers with gaps", refuses([200, 200, None] * 10**5), "refused")
    c.same("clean observations", storage([(200, 0), (200, 0), (0, 0)], 200), CLEAN)
    for what, samples in (("only missing ones", [None] * 6), ("one missing", [(200, 0), None, (0, 0)]), ("none", []),
                          ("rows that come back after deletion", [(x, 0) for x in (200, 0, 4, 0, 0, 0)]), ("a new row at the old number of rows", [(200, 1), (0, 0)])):
        c.true(f"observations with {what} are not clean", storage(samples, 200) != CLEAN, storage(samples, 200))


def profiles(c, number):
    """Who gets the record, in both models, and a summary stack that runs without it."""
    s = Stack(number, False, c)
    try:
        for kind, want in (("summary", {}), ("detail", {"api": "ro", "writer": "ro", "maintain": "ro", "enable": "rw", "disable": "rw"})):
            detail = kind == "detail"
            s.env |= dict.fromkeys(("FLOWWATCH_FLOW_OUTPUT", "FLOWWATCH_DETAIL_STORAGE"), "on") | {"FLOWWATCH_RAW_HOURS": "24", "FLOWWATCH_HOURLY_DAYS": "30", "FLOWWATCH_DAILY_DAYS": "30"} if detail else {}
            model = json.loads(s.dc("--profile", "tools", "config", "--format", "json", detail=detail).stdout)
            c.same(f"{kind}: who mounts the record", {n: "ro" if v.get("read_only") else "rw" for n, x in model["services"].items()
                                                     for v in x.get("volumes", []) if v["source"] == "detail-record"}, want)
            c.same(f"{kind}: who knows where it is", {n: x["environment"]["FLOWWATCH_DETAIL_RECORD"] for n, x in model["services"].items()
                                                     if "FLOWWATCH_DETAIL_RECORD" in (x.get("environment") or {})}, dict.fromkeys(want, RECORD))
            c.same(f"{kind}: has the volume", "detail-record" in model["volumes"], detail)
        s.up()
        s.bootstrap()
        until(lambda: s.login() == 200)
        s.send(100)
        s.expect_stored("summary: works", 100)
        c.same("summary: volumes", s.volumes(), {f"{s.project}_{x}" for x in ("accounts", "history", "summary-pipe")})
        c.same("summary: details are refused", s.flows(), 403)
    finally:
        s.close()


def volume(c, number):
    """Owner and modes of a new volume, whichever service comes first. Needs no database: disable records before it asks for one."""
    want = "65533:65533 755\n65533:65533 644"
    look = "stat -c '%u:%g %a' . detail.json"
    for first in ("api", "maintain", "writer", "disable"):
        s = Stack(number, True, c)
        try:
            if first != "disable":
                s.dc("up", "--no-start", "--no-deps", first)
            failed = s.command("disable", "--no-deps").returncode != 0
            c.same(f"{first} first: disable fails without a database, and records it", (failed, s.record().get("state"), s.helper(look).stdout.strip()), (True, "withdrawn", want))
            if first == "disable":
                c.same("the API's user can read it, and cannot change or add anything even with a writable mount",
                       [s.helper(x, user="65531:65531", ro=False, ok=False).returncode == 0 for x in ("cat detail.json", "echo x > detail.json", "echo x > new", "mv detail.json x")],
                       [True, False, False, False])
                box = f"{s.project}-copy"
                sh("docker", "create", "--name", box, "--label", "com.docker.compose.project=" + s.project, "flowwatch-private/store:" + run.TAG)
                sh("docker", "cp", box + ":/flowwatch-store", s.dir + "/store")
                sh("docker", "rm", box)
                before = s.record().get("token")
                sh("docker", "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL", "--user", "65533:65533", "-e", "FLOWWATCH_DETAIL_RECORD=" + RECORD,
                   "-v", f"{s.project}_detail-record:{RECORD}", "-v", s.dir + "/store:/store:ro", "--entrypoint", "sh",
                   "flowwatch-private/preflight:" + run.TAG, "-c", "umask 077; exec /store disable", ok=False)
                c.same("a replacement under umask 077 has the same modes", (s.record().get("token") != before, s.helper(look).stdout.strip()), (True, want))
        finally:
            s.close()


def outage(c, number):
    """The withdrawal comes while the database is away."""
    s = Stack(number, True, c)
    try:
        s.up("maintain")
        s.dc("up", "-d")
        s.bootstrap()
        until(lambda: s.login() == 200)
        s.send(50)
        s.expect_stored("before enable: summaries arrive", 50)
        c.true("before enable: details are refused", s.refused())
        c.true("enable: the writer listens", s.enable())
        s.fresh("positive control: details are readable", 200)
        first = s.record()
        grant = s.helper("cat detail.json").stdout
        c.same("record after enable", (first.get("state"), first.get("withdrawn_at_ms")), ("enabled", 0))
        end = threading.Event()

        def write():
            while not end.wait(1):
                s.plant(s.sent + 1)
        if PLANT == "unstable":
            threading.Thread(target=write, daemon=True).start()
        try:
            had = s.settled()
        finally:
            end.set()
        c.true("control: data is stored", had > 0, had)
        s.database(False)
        asked = time.time() * 1000
        code, _, told = s.withdraw()
        c.same("the withdrawal fails, and says that the record blocks and the deletion is open",
               (code != 0, told.get("blocked_by"), told.get("deletion_confirmed"), told.get("deadline")), (True, "detail record", False, "open"))
        w = s.record()
        at = w.get("withdrawn_at_ms", 0)
        c.true("and is recorded with its time", w.get("state") == "withdrawn" and asked - 1000 <= at <= time.time() * 1000, w.get("state"))
        if PLANT == "grant":
            s.put(grant)
        s.dc("restart", "-t", "5", "api", "writer", "maintain")
        until(lambda: s.login() == 200)
        c.true("refused after a restart during the outage", s.refused())
        s.send(50)
        s.expect_stored("summaries go on", s.sent)
        s.dc("stop", "maintain")  # so that nothing is deleted before it is counted
        answers, last, end = [], s.sent, threading.Event()

        def watch():
            while not end.wait(.1):
                answers.append(s.flows())

        def observe(seconds):
            """Looks again and again while new records arrive."""
            samples, stop = [], time.monotonic() + seconds
            while time.monotonic() < stop:
                s.send(10)
                samples.append(s.observe(last))
                time.sleep(.5)
            return samples
        t = threading.Thread(target=watch)
        t.start()
        try:
            s.database(True)
            s.dc("restart", "-t", "5", "writer")  # it must decide with the database there, not wait after its last refusal
            if PLANT == "missing":
                threading.Timer(4, lambda: sh("docker", "restart", "-t", "1", s.name("clickhouse"))).start()
            samples = observe(15)
            c.same(KEPT,
                   (storage(samples, had), {x[0] for x in samples if x}, len(samples) > 10), (CLEAN, {had}, True))
            s.dc("up", "-d")
            c.same("everything is deleted without anyone's help", until(lambda: s.rows() == 0, 60, 1), True)
            if PLANT == "write":
                threading.Timer(4, s.plant, [last + 1]).start()
            samples = observe(15)
            c.same(GONE, (storage(samples, 0), len(samples) > 10), (CLEAN, True))
        finally:
            end.set()
            t.join()
        c.same("details were refused with 503 every time while the database came back", (set(map(str, answers)), len(answers) > 50), ({"503"}, True))
        c.same("no automatic permission", s.record().get("state"), "withdrawn")
        code, _, told = s.withdraw()
        w = s.record()
        c.same("a repeated withdrawal succeeds and keeps the original time", (code, told.get("deletion_confirmed"), w.get("state"), w.get("withdrawn_at_ms")), (0, True, "off", at))
        s.expect_stored("no summary was lost", s.sent)
        c.true("only enable permits again", s.refused() and s.enable())
        last = s.sent
        s.fresh("and only new details come")
        c.same("control: the same query sees records that are stored", (s.observe(last) or (0, 0))[1], 100)
        now = s.record()
        out = s.logs()
        c.same("the record is in no log", [k for k in ("token", "revision") if not now.get(k) or str(now[k]) in out], [])
        s.dc("run", "--rm", "-T", "disable")
        s.dc("up", "-d", "--wait", "--remove-orphans", detail=False)
        c.same("back to summaries: no detail service, and the API has no record",
               (s.services() & DETAIL_ONLY, "detail-record" in json.dumps(s.inspect("api")["Mounts"])), (set(), False))
        s.login()
        c.same("back to summaries: details are refused", s.flows(), 403)
    finally:
        s.close()


def old_api(c, number):
    """Control: an API that does not ask for the record serves details again after the same outage, so these checks can see it."""
    s = Stack(number, True, c)
    try:
        s.extra = [s.override("old-api", {"api": {"image": OLD_API}})]
        s.begin()
        s.database(False)
        c.true("the withdrawal fails and is recorded", s.command("disable").returncode != 0 and s.record().get("state") == "withdrawn")
        s.dc("stop", "maintain")  # or it may delete before anyone looks
        s.database(True)
        c.true("CONTROL: details are readable again", until(lambda: isinstance(s.flows(), list) and s.flows(), 20))
    finally:
        s.close()


def damaged(c, number):
    """Anything but the right record refuses, and summaries go on."""
    s = Stack(number, True, c)
    try:
        s.begin()
        good, r = s.helper("cat detail.json").stdout, s.record()
        want = s.flows()

        def line(**change):
            return json.dumps({**r, **change}, separators=(",", ":")) + "\n"
        c.same("control: the test writes the same bytes", line() == good, True)
        now = int(time.time() * 1000)
        cases = {
            "empty": "", "cut off": good[:len(good) // 2], "not JSON": "hello\n", "twice": good + good, "text after it": good + "x", "no line end": good.rstrip("\n"),
            "a repeated field": good.replace("{", '{"version":1,', 1), "an unknown field": line(extra=1), "version 2": line(version=2), "an empty token": line(token=""),
            "more than 1024 bytes": line(token="x" * 1100), "state changing": line(state="changing"), "state withdrawn": line(state="withdrawn", revision=0, enabled_since_ms=0, withdrawn_at_ms=now),
            "state off": line(state="off", revision=0, enabled_since_ms=0, withdrawn_at_ms=now), "state Enabled": line(state="Enabled"), "withdrawn_at_ms -1": line(withdrawn_at_ms=-1),
            "withdrawn_at_ms 1": line(withdrawn_at_ms=1), "the revision before": line(revision=r["revision"] - 1), "the revision after": line(revision=r["revision"] + 1),
            "revision 0": line(revision=0), "the revision as text": line(revision=str(r["revision"])), "a revision over 64 bits": line(revision=2**64)}
        for what, text in cases.items():
            deletes = what in ("state withdrawn", "state off")  # maintenance obeys these two, and the data is still needed
            if deletes:
                s.dc("stop", "maintain")
            s.put(text)
            refused = s.refused()
            s.put(good)
            if deletes:
                s.dc("start", "maintain")
            c.same(f"record with {what}: refused, and the right one permits again", (refused, until(lambda: s.flows() == want, 10)), (True, True))
        s.put(good, "0600")
        c.true("a record that the API may not read: refused", s.refused())
        s.put(good)
        s.helper("mv detail.json real && ln -s real detail.json", ro=False)
        c.true("a link: refused", s.refused())
        s.helper("mv real detail.json && mv detail.json away", ro=False)
        c.true("no record: refused", s.refused())
        s.send(50)
        s.expect_stored("no record: summaries go on", s.sent)
        c.true("no record: maintenance reports it", until(lambda: '"detail_record":"missing or damaged"' in s.logs("maintain"), 30, 1))
        s.helper("mv away detail.json", ro=False)
        s.env["FLOWWATCH_RAW_HOURS"] = "23"
        s.dc("run", "--rm", "-T", "enable")
        new, text = s.record(), s.helper("cat detail.json").stdout
        c.true("a changed retention gets a new revision", new.get("revision", 0) > r["revision"] and new.get("enabled_since_ms") == r["enabled_since_ms"])
        s.put(good)
        c.true("the permission from before the change: refused", s.refused())
        s.put(text)
        c.true("the current one permits, and the data is still there", until(lambda: isinstance(s.flows(), list) and s.flows(), 40))
    finally:
        s.close()


def crossing(c, number):
    """The 24 hours end between two attempts, while data is still stored. The record gets an older time for this."""
    s = Stack(number, True, c)
    try:
        s.begin()
        s.dc("stop", "maintain")  # or it deletes first
        s.database(False)
        s.withdraw()
        due = time.time() + 12
        at = int(due * 1000) - 24 * 3600 * 1000
        s.put(json.dumps({**s.record(), "withdrawn_at_ms": at}, separators=(",", ":")) + "\n")
        told = s.withdraw()[2]
        c.same("an attempt just before the deadline", (told.get("deadline"), told.get("deletion_confirmed"), time.time() < due), ("open", False, True))
        s.database(True)
        time.sleep(max(0, due + 1 - time.time()))
        c.true("control: the data is still there", s.rows())
        code, _, told = s.withdraw()
        c.same("the next one deletes, reports the missed deadline and keeps the time",
               (code, told.get("deletion_confirmed"), told.get("deadline"), s.record().get("withdrawn_at_ms")), (0, True, "missed", at))
    finally:
        s.close()


def marker(c, number):
    """A record that could not be written is renamed to withdrawn- and the time. Such a name wins over any record beside it."""
    s = Stack(number, True, c)
    try:
        s.begin()
        want, at = s.flows(), int(time.time() * 1000) - 60000
        name = f"withdrawn-{at}"
        before = s.inspect("writer")["RestartCount"]
        s.dc("stop", "maintain")  # it obeys the marker too, and the data is still needed
        answers, end = [], threading.Event()

        def ask():
            while not end.is_set():
                began = time.monotonic()
                answers.append((began, s.flows()))
        askers = [threading.Thread(target=ask) for _ in range(3)]
        for t in askers:
            t.start()
        try:
            time.sleep(1)
            s.helper("touch " + name, ro=False)
            there = time.monotonic()
            time.sleep(2)
        finally:
            end.set()
            for t in askers:
                t.join()
        c.same("a marker arrives beside the right record while requests run: answers before it, none asked for after it",
               (any(isinstance(x, list) for t, x in answers if t < there), {str(x) for t, x in answers if t >= there} == {"503"}, sum(t >= there for t, _ in answers) > 5), (True, True, True))
        c.true("the API refuses", s.refused(), s.flows())
        s.send(50)
        s.expect_stored("summaries go on", s.sent)
        s.dc("restart", "-t", "5", "api")
        until(lambda: s.login() == 200)
        c.true("and after a restart", s.refused(), s.flows())
        c.true("the writer stops", until(lambda: s.inspect("writer")["RestartCount"] > before, 30, 1))
        s.helper(f"mv {name} away", ro=False)
        c.same("control: without the marker the same data is readable", until(lambda: s.flows() == want, 10), True)
        s.helper("mv away " + name, ro=False)
        s.dc("start", "maintain")
        c.same("maintenance deletes everything", until(lambda: s.rows() == 0, 60, 1), True)
        code = s.withdraw()[0]
        c.same("disable ends the withdrawal with the marker's time", (code, s.record().get("state"), s.record().get("withdrawn_at_ms")), (0, "off", at))
    finally:
        s.close()


def preserved(c, number):
    """Nobody can tell whether data without a valid record was withdrawn. So enable must neither permit nor delete it. Only a withdrawal deletes."""
    s = Stack(number, True, c)
    try:
        s.begin()
        good, r = s.helper("cat detail.json").stdout, s.record()
        want, had = s.flows(), s.settled()
        c.true("control: data is stored", had and had > 0, had)
        older = json.dumps({**r, "revision": r["revision"] - 1, "enabled_since_ms": r["enabled_since_ms"] - 1}, separators=(",", ":")) + "\n"
        for what, text, mode in (("missing", None, ""), ("damaged", "hello\n", "0644"), ("unreadable", good, "0000"), ("for another policy", older, "0644")):
            if text is None:
                s.helper("mv detail.json away", ro=False)
            else:
                s.put(text, mode)
            code = s.command("enable").returncode
            c.same(f"{what}: enable refuses, and every row is kept", (code != 0, s.settled()), (True, had))
            c.true(f"{what}: details stay refused", s.refused())
            s.put(good)
            c.same(f"{what}: with the right record the same data is readable", until(lambda: s.flows() == want, 20), True)
        s.helper("mv detail.json away", ro=False)
        code, _, told = s.withdraw()
        c.same("without a record, an explicit withdrawal deletes, and cannot prove the deadline", (code, s.record().get("state"), s.rows(), told.get("deadline")), (0, "off", 0, "unproven"))
        c.true("and then enable works", s.enable())
        s.fresh("from empty")
    finally:
        s.close()


def deadline(c, number):
    """Deletion later than 24 hours after the withdrawal is a missed deadline, also if it then succeeds. The record gets an older time for this."""
    s = Stack(number, True, c)
    try:
        s.begin()
        s.database(False)
        s.command("disable")
        w = s.record()
        late = w["withdrawn_at_ms"] - 25 * 3600 * 1000
        s.put(json.dumps({**w, "withdrawn_at_ms": late}, separators=(",", ":")) + "\n")
        s.dc("restart", "-t", "5", "maintain")
        late_told = s.withdraw()[2].get("deadline")
        c.same("another failed attempt reports the missed deadline", late_told, "missed")
        c.same("and keeps the original time", (s.record().get("state"), s.record().get("withdrawn_at_ms")), ("withdrawn", late))
        c.true("details stay refused", s.refused())
        c.true("while deleting fails, maintenance reports the missed deadline", until(lambda: '"withdrawal_overdue":true' in s.logs("maintain"), 25, 1))
        s.dc("stop", "maintain")
        s.database(True)
        c.true("control: the data is still there", s.rows())
        s.dc("start", "maintain")
        c.same("the late deletion happens", until(lambda: s.rows() == 0, 60, 1), True)
        c.true("and the run that succeeds too late reports that as well",
               until(lambda: any('"purged":true' in x and '"withdrawal_overdue":true' in x for x in s.logs("maintain").splitlines()), 15, 1))
        code, _, told = s.withdraw()
        c.same("the original time is still known at the end", (code, s.record().get("state"), s.record().get("withdrawn_at_ms")), (0, "off", late))
        c.true("and disable never calls that deadline met", told.get("deadline") in ("missed", "unproven"), told.get("deadline"))
    finally:
        s.close()


def containment(c, number):
    """Neither the record nor the database can take the withdrawal. The steps are those in README.md."""
    s = Stack(number, True, c)
    try:
        s.begin()
        s.extra = [s.override("read-only", {"disable": {"volumes": [f"detail-record:{RECORD}:ro"]}})]
        s.database(False)
        code, text, first = s.withdraw()
        c.same("disable fails and says that nothing blocks", (code != 0, "DETAIL IS NOT BLOCKED" in text, first.get("blocked_by"), bool(first.get("requested_at"))), (True, True, "NOTHING", True))
        c.same("the old permission is still there", s.record().get("state"), "enabled")
        s.database(True)
        c.true("CONTROL without the steps: details are readable again", until(lambda: isinstance(s.flows(), list) and s.flows(), 40))
        had = s.settled()
        s.database(False)

        s.dc("stop", "writer", "api")
        s.dc("up", "-d", "--no-deps", "api", detail=False)
        c.true("the API is back without details", until(lambda: s.login() == 200, 30))
        d = s.inspect("api")
        c.same("it has no record, no database account and no database network",
               ([x for x in ("detail-record", "store_read_flows") if x in json.dumps(d["Mounts"])], [x for x in d["NetworkSettings"]["Networks"] if x.endswith("_store")]), ([], []))
        s.database(True)
        sh("docker", "restart", "-t", "5", s.name("api"), s.name("maintain"), s.name("proxy"))
        until(lambda: s.login() == 200, 30)
        answers, end = [], time.monotonic() + 15
        while time.monotonic() < end:
            answers.append(s.flows())
            s.send(5)
            time.sleep(.2)
        c.same("with the database back and after a restart, details are always refused", (set(map(str, answers)), len(answers) > 20), ({"403"}, True))
        c.same("the writer stays stopped and nothing is stored", (s.inspect("writer")["State"]["Running"], s.settled(), had > 0), (False, had, True))
        s.expect_stored("summaries go on", s.sent)

        code = s.withdraw("-requested-at", first["requested_at"])[0]
        c.true("while the record cannot be written, disable still fails", code != 0, code)
        s.extra = []
        code, _, told = s.withdraw("-requested-at", first["requested_at"])
        c.same("once it can, disable succeeds", (code, told.get("deletion_confirmed"), s.record().get("state"), s.rows()), (0, True, "off", 0))
        c.same("with the noted time, the clock did not start again", (told.get("requested_at"), told.get("delete_by")), (first["requested_at"], first["delete_by"]))
        r = s.dc("run", "--rm", "-T", "maintain", "maintain", "-once", ok=False)
        c.true("maintenance confirms that nothing is stored", '"purged":true' in r.stdout + r.stderr)
        s.dc("up", "-d")
        until(lambda: s.login() == 200, 30)
        c.true("with both files again, details stay refused", s.refused())
        c.true("until enable", s.enable())
        s.fresh("and only new details come")
    finally:
        s.close()


# The number of checks of each case is fixed, so that a check cannot disappear unnoticed.
CASES = {"evidence": (evidence, 0, 10), "profiles": (profiles, 20, 10), "volume": (volume, 22, 10), "outage": (outage, 23, 24), "old-api": (old_api, 24, 4), "damaged": (damaged, 25, 33),
         "preserved": (preserved, 26, 18), "deadline": (deadline, 27, 11), "crossing": (crossing, 30, 5), "marker": (marker, 29, 10), "containment": (containment, 28, 17)}


def main():
    global OLD_API, PLANT
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--old-api", metavar="IMAGE", help="an API image from before the record, for the control old-api")
    p.add_argument("--plant", choices=PLANTS, help="failure control for outage, which must then fail: the old permission is put back, rows appear after the deletion, "
                   "the database is away during the observations, or the number of rows never settles")
    p.add_argument("--limit", type=int, default=900, help="seconds until everything is stopped and removed")
    p.add_argument("case", nargs="*", help=f"default: all of {', '.join(CASES)}")
    a = p.parse_args()
    chosen = a.case or [n for n in CASES if n != "old-api" or a.old_api]
    if set(chosen) - set(CASES) or len(set(chosen)) < len(chosen):
        p.error("an unknown case, or one named twice")
    if "old-api" in chosen and not a.old_api:
        p.error("old-api needs --old-api IMAGE")
    OLD_API, PLANT = a.old_api, a.plant
    if PLANT:
        if chosen != ["outage"]:
            p.error("--plant belongs to outage alone")
        CASES["outage"] = (outage, PLANTS[PLANT][0], CASES["outage"][2])  # so that the controls can run side by side
    run.TAG = os.environ.get("FLOWWATCH_TAG", "local")
    log = io.StringIO() if PLANT else None
    results = {n: Checks(n, log) for n in chosen}
    pool = ThreadPoolExecutor(4)
    work = {pool.submit(results[n].guard, lambda n=n: CASES[n][0](results[n], CASES[n][1])): n for n in chosen}
    late = wait(work, timeout=a.limit).not_done
    if late:
        print(f"FAIL not done after {a.limit} s: {' '.join(work[f] for f in late)}", flush=True)
        for s in STACKS:
            if os.path.isdir(s.dir):
                s.close()
        os._exit(1)
    if PLANT:
        print(log.getvalue(), end="")
        _, check, why = PLANTS[PLANT]
        caught = any(x.startswith("FAIL outage") and check in x and re.search(why, x.split(" expected ")[0]) for x in log.getvalue().splitlines())
        print(f"control {PLANT}: " + ("the fault was caught, as it must be" if caught else "NOT VALID, the fault was not caught"))
        return 1 if caught else 2
    failed = 0
    for n, c in results.items():
        bad = c.failed or c.count != CASES[n][2]
        failed += bool(bad)
        print(f"{n}: {c.count - c.failed} of {c.count} checks passed" + ("" if c.count == CASES[n][2] else f"; EXPECTED {CASES[n][2]} checks"))
    for n in CASES:
        if n not in chosen:
            print(f"{n}: NOT RUN")
    return bool(failed)


if __name__ == "__main__":
    sys.exit(main())
