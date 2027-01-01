"""The check against made-up answers of Docker, with a controlled clock. Needs no Docker.

python3 -m unittest discover qa/privacy/log-age
"""
import contextlib
import io
import json
import os
import stat
import tempfile
import unittest
from datetime import datetime, timedelta, timezone
from unittest import mock

import check

NOW = datetime(2027, 1, 20, 12, tzinfo=timezone.utc)
ZERO = "0001-01-01T00:00:00Z"
MARKER = "TEST-ONLY-174 192.0.2.1"


def at(hours_ago):
    return (NOW - timedelta(hours=hours_ago)).strftime("%Y-%m-%dT%H:%M:%S.%f123Z")  # nanoseconds, as Docker writes them


def one(age, service="api", project="flowwatch-private", image="flowwatch-private/api:local", driver="json-file", status="running", started=None, finished=ZERO, oneoff=False):
    return {"Id": os.urandom(32).hex(), "Name": "/" + MARKER, "Created": at(age), "Config": {"Image": image, "Env": [MARKER], "Labels": {"com.docker.compose.project": project, "com.docker.compose.service": service, "com.docker.compose.oneoff": str(oneoff)} if project else None},
            "HostConfig": {"LogConfig": {"Type": driver}}, "State": {"Status": status, "StartedAt": started or at(age), "FinishedAt": finished, "Error": MARKER}}


class Check(unittest.TestCase):
    def run_check(self, *found, args=(), clock=NOW, engine=None, inspect=None):
        ids = [c["Id"] for c in found]
        answers = {"info": json.dumps((engine or clock).isoformat()), "ps": "\n".join(ids), "inspect": inspect or json.dumps(found)}
        real = check.check
        with mock.patch.object(check, "docker", lambda op, *_: answers[op]), \
                mock.patch.object(check, "check", lambda *a: real(*a, clock=lambda: clock)), contextlib.redirect_stdout(io.StringIO()) as out:
            code = check.main(list(args))
        self.assertNotIn("TEST-ONLY", out.getvalue())
        return code, out.getvalue()

    def expect(self, code, text, *found, **more):
        got, out = self.run_check(*found, **more)
        self.assertEqual((got, text in out), (code, True), out)

    def test_ages(self):
        self.expect(0, "Docker's logs: VERIFIED", one(1), one(95.9, "proxy"))
        self.expect(1, "due in 72.0 h", one(96))
        self.expect(1, "due in 0.1 h", one(167.9))
        self.expect(1, "OVERDUE", one(168))
        self.expect(1, "OVERDUE", one(1), one(5000, "proxy"))

    def test_time_passes(self):
        """The same quiet container: fine at first, a warning in time, then overdue. A replacement is fine again."""
        quiet = one(0)
        for days, code in ((0, 0), (3.9, 0), (4.1, 1), (6.9, 1), (7, 1), (30, 1)):
            self.assertEqual(self.run_check(quiet, clock=NOW + timedelta(days=days))[0], code, days)

    def test_a_restart_proves_nothing(self):
        self.expect(1, "OVERDUE", one(200, started=at(1), finished=at(1.01)))

    def test_stopped_containers_keep_their_log(self):
        self.expect(1, "OVERDUE", one(200, "migrate", status="exited", finished=at(199)))

    def test_rotation_proves_nothing(self):
        """A busy log may hold only recent entries, but nothing here can show that."""
        self.expect(1, "OVERDUE", one(200, "collector", driver="local"))

    def test_failed_removal(self):
        self.expect(2, "could not finish removing", one(1), one(20, status="dead"))
        self.expect(1, "could not finish removing", one(1), one(170, status="removing"))

    def test_other_log_drivers(self):
        for driver in ("journald", "syslog", "fluentd", "awslogs", ""):
            self.expect(2, "goes to another place", one(1, driver=driver))
        self.expect(0, "keeps no log", one(500, driver="none"))

    def test_outside_text_is_never_printed(self):
        for found in (one(1, MARKER), one(200, MARKER, oneoff=True), one(1, MARKER, project=MARKER), one(1, image="flowwatch/" + MARKER, project="x"),
                      one(1, status=MARKER), one(1, driver=MARKER), one(200, MARKER, status="dead")):
            self.run_check(found)  # looks for the marker in every output
        self.expect(1, "other service: 200.0 h old", one(200, MARKER))
        self.expect(2, "its state is not known", one(1, status=MARKER))
        self.expect(2, "project 1 of those named", one(1), args=["--project", MARKER])

    def test_the_answer_must_match_the_list(self):
        young, old = one(1), one(200)
        for wrong in ([young, young], [young], [young, old, old], [young, one(1)], [young, old | {"Id": old["Id"][:12]}]):
            self.expect(2, "other containers than it listed", young, old, inspect=json.dumps(wrong))
        self.expect(1, "OVERDUE", young, old, inspect=json.dumps([old, young]))
        self.expect(2, "other containers than it listed", young, young)

    def test_clock(self):
        self.expect(2, "contradict", one(-2))
        self.expect(2, "contradict", one(-2, status="created", started=ZERO))
        self.expect(2, "contradict", one(5, started=at(9)))
        self.expect(2, "contradict", one(5, finished=at(-3)))
        self.expect(2, "contradict", one(5) | {"Created": ZERO})
        self.expect(2, "clocks", one(1), engine=NOW + timedelta(minutes=5))
        self.expect(2, "clocks", one(1), engine=NOW - timedelta(days=8))

    def test_nothing_is_overlooked(self):
        self.expect(2, "no containers")
        self.expect(2, "project 2 of those named", one(1), args=["--project", "flowwatch-private", "--project", "typo"])
        self.expect(2, "another project", one(1), one(1, project="restored"))
        self.expect(2, "another project", one(1), one(1, project=None))
        self.expect(0, "0 other containers", one(1), one(1, project="restored"), args=["--project", "flowwatch-private", "--project", "restored"])
        self.expect(0, "1 other containers", one(1), one(900, project="unrelated", image="busybox"))
        self.expect(2, "another project", one(1), one(900, project="5tuple", image="5tuple-collector"))
        self.expect(1, "enable (one-off): 200.0 h old, exited, OVERDUE", one(1), one(200, "enable", status="exited", oneoff=True))
        self.expect(1, "writer: 200.0 h old, OVERDUE", one(1), one(200, "writer"))  # left from the detail profile

    def test_the_pilot_stays_blocked(self):
        for found in ([one(1)], [one(200)], [one(1, driver="syslog")]):
            self.assertIn("stays blocked until a person", self.run_check(*found)[1])

    def test_a_missed_replacement(self):
        """Replaced on Monday, then never again. The daily check warns on Friday, three days before the limit."""
        monday = one(0)
        codes = [self.run_check(monday, clock=NOW + timedelta(days=d))[0] for d in range(8)]
        self.assertEqual(codes, [0, 0, 0, 0, 1, 1, 1, 1])

    def test_there_is_time_to_act(self):
        """Whatever the hour of the daily check, its first warning leaves a day to act and a day to spare. If one check is missed, the day to spare is left."""
        box = one(0)
        for first in range(0, 240):  # tenths of an hour after the replacement
            ages = [first / 10 + 24 * n for n in range(9)]
            warned = [a for a in ages if self.run_check(box, clock=NOW + timedelta(hours=a))[0] == 1]
            self.assertGreaterEqual(check.MAX - warned[0], check.ACT + check.MARGIN)
            self.assertGreaterEqual(check.MAX - warned[1], check.MARGIN)
        self.expect(1, "check again by 2027-01-21 12:00 UTC", one(120), one(1))
        self.expect(1, "check again now", one(144))
        self.expect(0, "check again by 2027-01-26 11:00 UTC", one(1), one(900, driver="none"))

    def test_previous_containers(self):
        """A young replacement does not account for the container it replaced."""
        old, new = one(100), one(0)
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "ids")
            args = ["--gone", path]
            code, ids = self.run_check(old, args=["--list"])
            self.assertEqual((code, ids.split()), (0, [old["Id"]]))
            with open(path, "w") as f:
                f.write(ids)
            self.expect(0, "1 previous containers were looked for", new, args=args)
            self.expect(1, "still there", new, old, args=args)
            self.expect(1, "still there", new, old | {"Config": {"Image": "busybox", "Labels": None}}, args=args)
            for bad in ("", "abc", MARKER, ids + "x"):
                with open(path, "w") as f:
                    f.write(bad)
                self.expect(2, "empty or damaged", new, args=args)
            self.expect(2, "cannot be read", new, args=["--gone", path + "x"])
        self.assertEqual(self.run_check(one(1, project="unrelated", image="busybox"), args=["--list"])[0], 2)

    def test_overdue_counts_first(self):
        self.expect(1, "DUE", one(300), one(1, driver="syslog"))

    def test_odd_answers(self):
        for bad in ("", "null", "[]", "{}", "[{}]", "[1]", json.dumps([one(1) | {"Created": "yesterday"}]), json.dumps([one(1) | {"Created": "2027-01-20T11:00:00"}])):
            self.expect(2, "NOT VERIFIED", one(1), inspect=bad or " ")

    def test_ids_must_be_complete(self):
        """Also if both answers of Docker agree on a bad one."""
        good = one(1)
        for bad in (good["Id"][:12], "z" * 64, good["Id"].upper().replace("0", "A"), good["Id"] + "0"):
            for args in ([], ["--list"]):
                self.expect(2, "not a full container ID", one(1), good | {"Id": bad}, args=args)
        self.assertEqual(self.run_check(good, args=["--list"]), (0, good["Id"] + "\n"))

    def test_limits(self):
        self.expect(1, "OVERDUE", one(25), args=["--limit", "24", "--within", "2"])
        for bad in (["--limit", "169"], ["--limit", "nan"], ["--limit", "-1"], ["--within", "x"]):
            with self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()):
                self.run_check(one(1), args=bad)

    def test_engine_that_fails(self):
        """The real call of a program named docker: missing, failing with private text, or silent."""
        for script, reason in ((None, "did not answer"), (f"echo '{MARKER}' >&2; exit 1", "info failed"), ("exec sleep 5", "did not answer")):
            with tempfile.TemporaryDirectory() as bin_, mock.patch.dict(os.environ, {"PATH": bin_ + os.pathsep + "/usr/bin:/bin" if script else bin_}):
                if script:
                    path = os.path.join(bin_, "docker")
                    with open(path, "w") as f:
                        f.write("#!/bin/sh\n" + script + "\n")
                    os.chmod(path, stat.S_IRWXU)
                real = check.subprocess.run
                with mock.patch.object(check.subprocess, "run", lambda *a, **k: real(*a, **k | {"timeout": 1})), contextlib.redirect_stdout(io.StringIO()) as out:
                    self.assertEqual(check.main([]), 2)
                self.assertIn(reason, out.getvalue())
                self.assertNotIn("TEST-ONLY", out.getvalue())

    def test_a_container_that_vanishes(self):
        calls = []

        left = one(1)

        def docker(op, *args):
            calls.append(op)
            if op == "ps":
                return left["Id"] + (" " + "b" * 64 if calls.count("ps") == 1 else "")
            if "b" * 64 in args:
                raise check.Unverified("docker inspect failed")
            return json.dumps([left])
        with mock.patch.object(check, "docker", docker):
            self.assertEqual(len(check.containers()), 1)

    def test_every_container_is_asked_for(self):
        asked = []

        def docker(*args):
            asked.append(args)
            return "a" * 64 + " " + "b" * 64 if args[0] == "ps" else json.dumps([one(1)])  # one of two
        with mock.patch.object(check, "docker", docker), self.assertRaises(check.Unverified):
            check.containers()
        self.assertIn("--all", asked[0])


if __name__ == "__main__":
    unittest.main()
