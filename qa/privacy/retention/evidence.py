"""What an answer, a series of answers or a search really shows. Needs no stack, see test_evidence.py."""
import json
import os
import re

CODES = {400: {"invalid_request", "invalid_cursor"}, 401: {"sign_in_required", "sign_in_failed"}, 403: {"forbidden"}, 410: {"cursor_expired"},
         429: {"too_many_requests", "too_many_attempts"}, 503: {"unavailable"}, 504: {"timeout"}}
PROXY = re.compile(rb"<html>\r\n<head><title>(50[24]) [A-Za-z- ]+</title></head>\r\n<body>\r\n<center><h1>\1 [A-Za-z- ]+</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>\r\n")
LISTS = {"windows": "rows", "flows": "flows", "rankings": "items"}
SAMPLES = 10  # answers needed on each side of an expiry
SLOW = 2  # seconds after an expiry from which an answer counts as late, whenever it was asked for


def nonzero(x):
    if x is None:  # no record reported this value
        return False
    if isinstance(x, dict):
        return any(map(nonzero, x.values()))
    return float(x) != 0


def judge(op, status, body):
    """The status and a word. Only an exact, known refusal is "refused", and only an answer without any trace of records is "empty"."""
    if not isinstance(status, int):
        return status, "no answer"
    if status in (502, 504) and PROXY.fullmatch(body or b""):
        return status, "proxy page"
    try:
        answer = json.loads(body)
        if status != 200:
            known = isinstance(answer, dict) and list(answer) == ["error"] and answer["error"] in CODES.get(status, ())
            return status, "refused" if known else "unexpected body"
        rows, totals = answer[LISTS[op]], answer["totals"]
        found = int(totals["counts"]["records"]) > 0 if op == "windows" else len(rows) > 0
        trace = len(rows) > 0 or nonzero(totals) or answer.get("next_cursor") is not None
    except (TypeError, ValueError, KeyError):
        return status, "unexpected body"
    return status, "data" if found else "contradiction" if trace else "empty"


def around(seen):
    """Answers before an expiry, after it, and those under way, from (seconds left when asked, answer, seconds left when answered)."""
    before = [v for asked, v, answered in seen if answered > 0]
    after = [v for asked, v, answered in seen if asked <= 0 or answered <= -SLOW]
    under_way = [v for asked, v, answered in seen if asked > 0 >= answered > -SLOW]
    return before, after, under_way


def expiry(seen, early, late):
    """What is wrong with a series of answers around an expiry. An empty list means that it was seen from both sides."""
    before, after, under_way = around(seen)
    wrong = [f"only {len(x)} answers {side}" for side, x in (("before", before), ("after", after)) if len(x) < SAMPLES]
    wrong += [f"{side}: {v!r}" for side, x, allowed in (("before", before, [early]), ("after", after, [late]), ("under way", under_way, [early, late])) for v in x if v not in allowed]
    return wrong


class Incomplete(Exception):
    """A search did not see everything. Says neither where nor what."""


def texts(root, vanishing=False):
    """Every file below a directory. Anything that cannot be read stops the search.

    vanishing is for a running database, which merges files away. Only missing files are forgiven then, and never the directory itself."""
    def failed(e):
        if not (vanishing and isinstance(e, FileNotFoundError) and e.filename != root):
            raise Incomplete(f"the search is incomplete: {type(e).__name__}") from None
    for at, _, files in os.walk(root, onerror=failed):
        for file in files:
            try:
                with open(os.path.join(at, file), "rb") as f:
                    data = f.read()
            except OSError as e:
                failed(e)
                continue
            yield data.decode("latin1")
