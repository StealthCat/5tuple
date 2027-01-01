"""Bad evidence, planted next to good evidence. Needs no root, no Docker and no network: python3 -m unittest discover qa/privacy/retention"""
import contextlib
import copy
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

body = lambda x: json.dumps(x).encode()
with open(HERE + "/../../../contracts/api/examples.json", encoding="utf-8") as f:
    EXAMPLES = [x["response"] for x in json.load(f)]
ZERO = {"value": None, "reported_records": "0"}
GAP = {"source_id": "0" * 31 + "1", "start_utc": "2026-12-01T13:40:00Z", "end_utc": "2026-12-01T13:42:00Z", "reason": "missing"}


def example(key):
    return copy.deepcopy(next(x for x in EXAMPLES if key in x and "totals" in x))


def empty(op):
    """An answer as the API gives it when nothing is stored."""
    x = example({"windows": "rows", "flows": "flows", "rankings": "items"}[op])
    x["coverage"] = {"state": "none", "reasons": ["missing"], "gaps": [GAP], "gaps_truncated": False}
    if op == "windows":
        x |= {"rows": [], "next_cursor": None}
        x["totals"] = {"windows": 0, "covered_seconds": 0, "counts": dict.fromkeys(x["totals"]["counts"], "0")}
        return x
    x["totals"] = {"records": "0", "bytes": dict(ZERO), "packets": dict(ZERO)}
    x["sampling"] = {"state": "none", "records_with_evidence": "0"}
    return x | ({"flows": [], "next_cursor": None} if op == "flows" else {"items": [], "total_keys": "0", "without_key": "0"})


class Answers(unittest.TestCase):
    def check(self, want, op, status, data):
        self.assertEqual(evidence.judge(op, status, data), (status, want), data)

    def test_refusals(self):
        for status, code in ((401, "sign_in_required"), (403, "forbidden"), (410, "cursor_expired"), (503, "unavailable")):
            good = body({"error": code})
            for op in ("windows", "flows", "rankings", None):
                self.check("refused", op, status, good)
            for extra in ({"totals": {"counts": {"records": "400"}}}, {"flows": [{"bytes": "1"}]}, {"items": []}, {"next_cursor": "x"}, {"accounts": [{"name": "x"}]}, {"message": "x"}):
                self.check("unexpected body", "windows", status, body({"error": code} | extra))
                self.check("unexpected body", "flows", status, body(extra))
            for bad in (b"", None, b"x", b"[]", b"null", b"\xff", body({"error": "other"}), body({"error": [code]}), good + b"x", body({"error": {"code": code}}),
                        b'{"error":{"records":400},' + good[1:], good[:-1] + b"," + good[1:], good.decode().encode("utf-16")):
                self.check("unexpected body", "flows", status, bad)
        self.check("unexpected body", "flows", 401, body({"error": "forbidden"}))
        self.check("unexpected body", "flows", 500, body({"error": "unavailable"}))

    def test_proxy_and_no_answer(self):
        page = b"<html>\r\n<head><title>502 Bad Gateway</title></head>\r\n<body>\r\n<center><h1>502 Bad Gateway</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>\r\n"
        self.check("proxy page", "flows", 502, page)
        self.check("unexpected body", "flows", 502, page + b"198.51.100.1")
        self.check("unexpected body", "flows", 401, page)
        self.check("no answer", "flows", "TimeoutError", None)

    def test_examples_of_the_contract(self):
        seen = 0
        for x in EXAMPLES:
            for op, key in (("windows", "rows"), ("flows", "flows"), ("rankings", "items")):
                if key in x and "totals" in x:
                    seen += 1
                    self.assertNotEqual(evidence.judge(op, 200, body(x))[1], "unexpected body")
                    for other in {"windows", "flows", "rankings"} - {op}:
                        self.check("unexpected body", other, 200, body(x))
        self.assertGreater(seen, 7)
        for op, key in (("windows", "rows"), ("flows", "flows"), ("rankings", "items")):
            self.check("data", op, 200, body(example(key)))

    def test_empty(self):
        for op in ("windows", "flows", "rankings"):
            self.check("empty", op, 200, body(empty(op)))
            self.check("empty", op, 200, body(empty(op) | {"coverage": {"state": "complete", "reasons": [], "gaps": [], "gaps_truncated": False}}))
            self.check("unexpected body", None, 200, body(empty(op)))

    def test_hidden_data(self):
        for op, key in (("windows", "rows"), ("flows", "flows"), ("rankings", "items")):
            good, row = empty(op), json.dumps(example(key)[key])
            # a repeated key at the top, and one further down
            self.check("unexpected body", op, 200, f'{{"{key}":{row},'.encode() + body(good)[1:])
            self.check("unexpected body", op, 200, body(good).replace(b'"totals": {', b'"totals": {"%s": "400", ' % (b"windows" if op == "windows" else b"records")))
            for extra in ({"accounts": [{}]}, {"error": "unavailable"}, {"flows" if op != "flows" else "rows": [{"bytes": "1"}]}):
                self.check("unexpected body", op, 200, body(good | extra))
            for inside in ("totals", "coverage", "freshness", "range"):
                self.check("unexpected body", op, 200, body(good | {inside: good[inside] | {"note": "198.51.100.1"}}))
            for bad in ({key: {}}, {key: None}, {key: "x"}, {"totals": None}, {"totals": []}, {"totals": {}}):
                self.check("unexpected body", op, 200, body(good | bad))
            for missing in good:
                self.check("unexpected body", op, 200, body({k: v for k, v in good.items() if k != missing}))
        self.check("unexpected body", "flows", 200, b'{"flows":{},"totals":null}')
        for bad in (b"", b"{}", b"[]", b"NaN"):
            self.check("unexpected body", "flows", 200, bad)

    def test_contradictions(self):
        one = {"value": "7", "reported_records": "1"}
        cursor = example("flows")["next_cursor"]
        for op, more in (("flows", {"next_cursor": cursor}), ("flows", {"sampling": {"state": "mixed", "records_with_evidence": "1"}}), ("rankings", {"total_keys": "3"}), ("flows", {"sampling": {"state": "reported", "records_with_evidence": "0"}}),
                         ("rankings", {"without_key": "1"}), ("windows", {"next_cursor": cursor}),
                         ("flows", {"totals": {"records": "3", "bytes": ZERO, "packets": ZERO}}), ("flows", {"totals": {"records": "0", "bytes": one, "packets": ZERO}})):
            self.check("contradiction", op, 200, body(empty(op) | more))

    def test_rows(self):
        """Rows are checked down to the flow, whose form is another contract."""
        good = example("flows")
        self.check("data", "flows", 200, body(good))
        for where in (lambda x: x["flows"][0], lambda x: x["flows"][0]["flow"]):
            bad = copy.deepcopy(good)
            where(bad)["note"] = "x"
            self.check("unexpected body", "flows", 200, body(bad))

    def test_checker(self):
        for rule, good, bad in (({"type": "integer", "minimum": 1}, 1, True), ({"type": "string", "pattern": "^a$"}, "a", "a\n"), ({"const": 1}, 1, True),
                                ({"format": "ipv4"}, "192.0.2.1", "2001:db8::1"), ({"if": {"type": "string"}, "then": {"const": "x"}, "else": {"type": "null"}}, None, "y"),
                                ({"type": "array", "uniqueItems": True, "maxItems": 2}, [1, 2], [1, 1])):
            self.assertTrue(evidence.fits(good, rule))
            self.assertFalse(evidence.fits(bad, rule))
        with self.assertRaises(KeyError):
            evidence.fits("x", {"type": "string", "not": {}})


class Expiry(unittest.TestCase):
    before = [(x / 10, "old", x / 10 - .05) for x in range(30, 2, -1)]
    after = [(-x / 10, "new", -x / 10 - .05) for x in range(0, 30)]

    def test_both_sides(self):
        self.assertEqual(evidence.expiry(self.before + [(.02, "old", -.03)] + self.after, "old", "new"), [])

    def test_missing_side(self):
        self.assertEqual(evidence.expiry(self.before + [(.02, "new", -6)], "old", "new"), ["1 x only 1 answers after"])
        self.assertEqual(evidence.expiry(self.after, "old", "new"), ["1 x only 0 answers before"])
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


class Series(unittest.TestCase):
    def test_nothing_is_replaced(self):
        seen, empty_, refused = (200, "data"), (200, "empty"), (503, "refused")
        known = seen, empty_, refused
        for answers, want in (([refused, seen], (seen, [])), ([seen, refused, empty_], (seen, [])), ([refused, empty_], (empty_, [])), ([empty_, refused], (refused, [])),
                              ([(200, "unexpected body"), refused, seen], (seen, [(200, "unexpected body")])), ([seen, ("TimeoutError", "no answer"), empty_], (seen, [("TimeoutError", "no answer")])),
                              ([refused, (401, "refused"), (503, "unexpected body"), (401, "refused")], ((401, "refused"), [(401, "refused"), (503, "unexpected body")])), ([], (None, []))):
            self.assertEqual(evidence.outcome(answers, *known), want)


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
