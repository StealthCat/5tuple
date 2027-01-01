"""Bad evidence, planted next to good evidence. Needs no root, no Docker and no network: python3 -m unittest discover qa/privacy/retention"""
import contextlib
import importlib.util
import io
import json
import os
import sys
import tempfile
import threading
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
spec = importlib.util.spec_from_file_location("retention_run", HERE + "/run.py")
run = importlib.util.module_from_spec(spec)
spec.loader.exec_module(run)
evidence = run.evidence

NONE = {"records": "0", "bytes": {"value": None, "reported_records": "0"}}
body = lambda **x: json.dumps(x).encode()
flows = lambda rows=(), totals=NONE, cursor=None: body(flows=list(rows), totals=totals, next_cursor=cursor)
windows = lambda n, rows=(): body(rows=list(rows), totals={"counts": {"records": str(n)}, "windows": 0}, next_cursor=None)


class Answers(unittest.TestCase):
    def check(self, want, op, status, data):
        self.assertEqual(evidence.judge(op, status, data), (status, want))

    def test_refusals(self):
        for status, code in ((401, "sign_in_required"), (403, "forbidden"), (410, "cursor_expired"), (503, "unavailable")):
            for op in ("windows", "flows", "rankings", None):
                self.check("refused", op, status, body(error=code))
            for extra in ({"totals": {"counts": {"records": "400"}}}, {"flows": [{"bytes": "1"}]}, {"items": []}, {"next_cursor": "x"}, {"accounts": [{"name": "x"}]}, {"message": "x"}):
                self.check("unexpected body", "windows", status, body(error=code, **extra))
                self.check("unexpected body", "flows", status, body(**extra))
            for bad in (b"", None, b"x", b"[]", b"null", body(error="other"), body(error=["forbidden"]), body(error=code) + b"x", body(error={"code": code})):
                self.check("unexpected body", "flows", status, bad)
        self.check("unexpected body", "flows", 401, body(error="forbidden"))
        self.check("unexpected body", "flows", 500, body(error="unavailable"))

    def test_proxy_and_no_answer(self):
        page = b"<html>\r\n<head><title>502 Bad Gateway</title></head>\r\n<body>\r\n<center><h1>502 Bad Gateway</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>\r\n"
        self.check("proxy page", "flows", 502, page)
        self.check("unexpected body", "flows", 502, page + b"198.51.100.1")
        self.check("unexpected body", "flows", 401, page)
        self.check("no answer", "flows", "TimeoutError", None)

    def test_answers(self):
        self.check("data", "flows", 200, flows([{}], {"records": "1"}))
        self.check("data", "windows", 200, windows(400, [{}]))
        self.check("empty", "flows", 200, flows())
        self.check("empty", "windows", 200, windows(0))
        for data in (flows(totals={"records": "3"}), flows(cursor="x"), flows(totals=NONE | {"bytes": {"value": "7"}})):
            self.check("contradiction", "flows", 200, data)
        self.check("contradiction", "windows", 200, windows(0, [{}]))
        for bad in (b"", b"{}", b"[]", body(error="unavailable"), body(flows=None, totals=NONE), body(flows=[])):
            self.check("unexpected body", "flows", 200, bad)


class Expiry(unittest.TestCase):
    before = [(x / 10, "old", x / 10 - .05) for x in range(30, 2, -1)]
    after = [(-x / 10, "new", -x / 10 - .05) for x in range(0, 30)]

    def test_both_sides(self):
        self.assertEqual(evidence.expiry(self.before + [(.02, "old", -.03)] + self.after, "old", "new"), [])

    def test_missing_side(self):
        self.assertEqual(evidence.expiry(self.before + [(.02, "new", -6)], "old", "new"), ["only 1 answers after"])
        self.assertEqual(evidence.expiry(self.after, "old", "new"), ["only 0 answers before"])
        self.assertEqual(len(evidence.expiry([], "old", "new")), 2)

    def test_wrong_answers(self):
        for extra in ((-1, "old", -1.1), (.02, "old", -6), (.02, (503, "refused"), -.1), (-1, (503, "refused"), -1.1), (2, "new", 1.9)):
            self.assertEqual(len(evidence.expiry(self.before + self.after + [extra], "old", "new")), 1, extra)


class Search(unittest.TestCase):
    def test_everything_or_nothing(self):
        with tempfile.TemporaryDirectory() as d:
            for name in ("history", "accounts"):
                os.makedirs(f"{d}/{name}/secret-place")
                with open(f"{d}/{name}/secret-place/file", "w") as f:
                    f.write("marker")
            self.assertEqual(list(evidence.texts(d + "/history")), ["marker"])
            real_scan, real_open = os.scandir, open

            def deny(real, error):
                def f(path, *a, **k):
                    if str(path).startswith(d + "/accounts/"):
                        raise error(2, "no", path)
                    return real(path, *a, **k)
                return f
            for where, real in (("os.scandir", real_scan), ("builtins.open", real_open)):
                for vanishing in (False, True):
                    with mock.patch(where, deny(real, PermissionError)):
                        self.assertEqual(list(evidence.texts(d + "/history", vanishing)), ["marker"])
                        with self.assertRaises(evidence.Incomplete) as e:
                            list(evidence.texts(d + "/accounts", vanishing))
                        self.assertNotIn("secret-place", str(e.exception))
                        self.assertNotIn(d, str(e.exception))
                with mock.patch(where, deny(real, FileNotFoundError)):
                    self.assertEqual(list(evidence.texts(d + "/accounts", True)), [])
                    with self.assertRaises(evidence.Incomplete):
                        list(evidence.texts(d + "/accounts"))
            for vanishing in (False, True):
                with self.assertRaises(evidence.Incomplete):
                    list(evidence.texts(d + "/missing", vanishing))


class Callers(unittest.TestCase):
    def test_at_the_same_time(self):
        """Everyone is held just before the headers are made, when a shared cookie would be somebody else's."""
        people, sent = {"/one": "cookie=1", "/two": "cookie=2", "/nobody": None}, {}
        barrier = threading.Barrier(len(people))

        class Connection:
            def __init__(self, *a, **k):
                barrier.wait(5)

            def request(self, method, path, body=None, headers=()):
                sent[path] = headers.get("Cookie")

            def getresponse(self):
                return mock.Mock(status=200, headers={}, read=lambda: b"{}")

            def close(self):
                pass
        s = run.Stack.__new__(run.Stack)
        s.dir, s.port, s.origin, s.cookie = "", 1, "", "cookie=shared"
        with mock.patch.object(run.base.http.client, "HTTPSConnection", Connection), mock.patch.object(run.base.ssl, "create_default_context"):
            threads = [threading.Thread(target=s.ask, args=(cookie, "GET", path)) for path, cookie in people.items()]
            for t in threads:
                t.start()
            for t in threads:
                t.join()
        self.assertEqual(sent, people)
        self.assertEqual(s.cookie, "cookie=shared")


class Known(unittest.TestCase):
    def test_only_the_exact_result(self):
        seen, required = (200, "data"), ((200, "empty"), (503, "refused"))
        for got in (seen, *required, (503, "unexpected body"), (200, "contradiction"), (200, "unexpected body"), ("TimeoutError", "no answer"), (401, "refused")):
            c, out = run.Checks("x"), io.StringIO()
            c.out = out
            with contextlib.redirect_stdout(out):
                c.unsafe(171, "details", got, seen, *required)
            self.assertEqual((len(c.open), c.failed), (1, 0) if got == seen else (0, 1), got)
            self.assertEqual("has the required result now" in out.getvalue(), got in required, got)


if __name__ == "__main__":
    unittest.main()
