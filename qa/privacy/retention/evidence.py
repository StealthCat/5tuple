"""What an answer, a series of answers or a search really shows. Needs no stack, see test_evidence.py."""
import collections
import ipaddress
import json
import os
import re

CONTRACTS = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "..", "contracts")


def schema(name):
    with open(os.path.join(CONTRACTS, name), encoding="utf-8") as f:
        return json.load(f)


API, FLOW = schema("api/openapi.json"), schema("flow-v1/schema.json")
CODES = {400: {"invalid_request", "invalid_cursor"}, 401: {"sign_in_required", "sign_in_failed"}, 403: {"forbidden"}, 410: {"cursor_expired"},
         429: {"too_many_requests", "too_many_attempts"}, 503: {"unavailable"}, 504: {"timeout"}}
PROXY = re.compile(rb"<html>\r\n<head><title>(50[24]) [A-Za-z- ]+</title></head>\r\n<body>\r\n<center><h1>\1 [A-Za-z- ]+</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>\r\n")
ANSWERS = {"windows": ("WindowsResponse", "rows"), "flows": ("FlowsResponse", "flows"), "rankings": ("RankingsResponse", "items")}
SAMPLES = 10  # answers needed on each side of an expiry
SLOW = 2  # seconds after an expiry from which an answer counts as late, whenever it was asked for


def unique(pairs):
    """Of a repeated key, JSON readers show only the last value, which could hide data."""
    if len(dict(pairs)) != len(pairs):
        raise ValueError("repeated key")
    return dict(pairs)


def constant(name):
    raise ValueError(name)


def parse(body):
    return json.loads(body.decode("utf-8"), object_pairs_hook=unique, parse_constant=constant)


TYPES = {"object": dict, "array": list, "string": str, "integer": int, "number": (int, float), "boolean": bool, "null": type(None)}
UTC = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z")


def address(version):
    def check(x):
        try:
            return ipaddress.ip_address(x).version == version
        except ValueError:
            return False
    return check


FORMATS = {"date-time": lambda x: UTC.fullmatch(x) is not None, "ipv4": address(4), "ipv6": address(6)}


def fits(x, rule, root=API):
    """Whether a value has exactly the form that the contract gives it. Knows only the words that the contracts use, and stops at any other."""
    text, number, many, named = isinstance(x, str), isinstance(x, (int, float)) and not isinstance(x, bool), isinstance(x, list), isinstance(x, dict)

    def follow(ref):
        file, _, path = ref.partition("#/")
        there = {"": root, "../flow-v1/schema.json": FLOW}[file]
        target = there
        for part in path.split("/"):
            target = target[part]
        return fits(x, target, there)
    checks = {
        "$ref": follow,
        "anyOf": lambda v: any(fits(x, i, root) for i in v),
        "if": lambda v: fits(x, rule.get("then" if fits(x, v, root) else "else", {}), root),
        "type": lambda v: isinstance(x, TYPES[v]) and not (isinstance(x, bool) and v != "boolean"),
        "enum": lambda v: any(x == i and type(x) is type(i) for i in v),
        "const": lambda v: x == v and type(x) is type(v),
        "pattern": lambda v: not text or re.search(v.replace("$", r"\Z"), x) is not None,
        "format": lambda v: not text or FORMATS[v](x),
        "minLength": lambda v: not text or len(x) >= v, "maxLength": lambda v: not text or len(x) <= v,
        "minimum": lambda v: not number or x >= v, "maximum": lambda v: not number or x <= v, "exclusiveMinimum": lambda v: not number or x > v,
        "minItems": lambda v: not many or len(x) >= v, "maxItems": lambda v: not many or len(x) <= v,
        "uniqueItems": lambda v: not many or not v or len({json.dumps(i, sort_keys=True) for i in x}) == len(x),
        "items": lambda v: not many or all(fits(i, v, root) for i in x),
        "minProperties": lambda v: not named or len(x) >= v,
        "propertyNames": lambda v: not named or all(fits(i, v, root) for i in x),
        "required": lambda v: not named or set(v) <= set(x),
        "properties": lambda v: not named or all(fits(x[k], v[k], root) for k in v if k in x),
        "additionalProperties": lambda v: not named or all(fits(x[k], v, root) if v is not False else False for k in set(x) - set(rule.get("properties", {}))),
    }
    return all(checks[word](value) for word, value in rule.items() if word not in ("description", "title", "default", "then", "else"))


def nonzero(x):
    if x is None:  # no record reported this value
        return False
    if isinstance(x, dict):
        return any(map(nonzero, x.values()))
    return int(x) != 0


def judge(op, status, body):
    """The status and a word. Only an exact, known refusal is "refused". Only an answer in the form of the contract can hold "data",
    and only one without any trace of records is "empty"."""
    if not isinstance(status, int):
        return status, "no answer"
    if status in (502, 504) and PROXY.fullmatch(body or b""):
        return status, "proxy page"
    try:
        answer = parse(body or b"")
    except (ValueError, RecursionError):
        return status, "unexpected body"
    if status != 200:
        known = isinstance(answer, dict) and list(answer) == ["error"] and isinstance(answer["error"], str) and answer["error"] in CODES.get(status, ())
        return status, "refused" if known else "unexpected body"
    if op not in ANSWERS:
        return status, "unexpected body"
    form, rows = ANSWERS[op]
    if not fits(answer, API["components"]["schemas"][form]):
        return status, "unexpected body"
    totals = answer["totals"]
    found = int(totals["counts"]["records"]) > 0 if op == "windows" else len(answer[rows]) > 0
    counts = [totals, answer.get("total_keys"), answer.get("without_key"), answer.get("sampling", {}).get("records_with_evidence")]
    trace = len(answer[rows]) > 0 or any(map(nonzero, counts)) or answer.get("next_cursor") is not None or answer.get("sampling", {}).get("state", "none") != "none"
    return status, "data" if found else "contradiction" if trace else "empty"


def outcome(answers, seen, *required):
    """One result for a series: the known unsafe one if it ever came, otherwise the last. And apart from it, everything that is neither known nor required."""
    odd = [x for x in dict.fromkeys(answers) if x != seen and x not in required]
    return (seen if seen in answers else answers[-1] if answers else None), odd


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
    return [f"{n} x {what}" for what, n in collections.Counter(wrong).items()]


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
