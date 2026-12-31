"""Validator for docs/summary-v1.md rows."""
import json
import re
from datetime import datetime, timezone

COUNTERS = ("datagrams", "rejected", "invalid", "missing_template", "templates", "options",
            "records", "ipv4", "ipv6", "vlan", "interfaces", "sampling", "octets")
KEYS = ("schema", "end_utc", "seconds") + COUNTERS
_UTC = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|\+00:00)", re.I)


class ContractError(ValueError):
    pass


def _pairs(pairs):
    out = dict(pairs)
    if len(out) != len(pairs):
        raise ContractError("duplicate key")
    return out


def _constant(name):
    raise ContractError(f"non-JSON number {name}")


def parse_time(text):
    if not isinstance(text, str) or not _UTC.fullmatch(text):
        raise ContractError("end_utc is not RFC 3339 UTC")
    whole, frac = re.match(r"([^.Z+]+)(?:\.(\d+))?", text.upper()).groups()
    try:
        base = datetime.strptime(whole, "%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc)
    except ValueError as e:
        raise ContractError("end_utc is not a real time") from e
    return base.timestamp() + float("0." + (frac or "0"))


def parse_row(line):
    """Return a validated row. Unknown keys fail: v1 output must not carry undocumented data."""
    try:
        row = json.loads(line, object_pairs_hook=_pairs, parse_constant=_constant)
    except json.JSONDecodeError as e:
        raise ContractError(f"not one JSON object per line: {e.msg}") from e
    if not isinstance(row, dict):
        raise ContractError("row is not an object")
    if re.search(r"\s", line):
        raise ContractError("row is not compact")
    missing, extra = set(KEYS) - set(row), set(row) - set(KEYS)
    if missing or extra:
        raise ContractError(f"missing keys {sorted(missing)}, undocumented keys {sorted(extra)}")
    if type(row["schema"]) is not int or row["schema"] != 1:
        raise ContractError("schema is not 1")
    parse_time(row["end_utc"])
    if type(row["seconds"]) not in (int, float) or row["seconds"] <= 0:
        raise ContractError("seconds is not a number above zero")
    for k in COUNTERS:
        if type(row[k]) is not int or not 0 <= row[k] < 2**64:
            raise ContractError(f"{k} is not an unsigned 64-bit integer")
    for k in ("ipv4", "ipv6", "vlan", "interfaces"):
        if row[k] > row["records"]:
            raise ContractError(f"{k} exceeds records")
    if row["sampling"] > row["records"] + row["options"]:
        raise ContractError("sampling exceeds records + options")
    for k in ("invalid", "missing_template"):
        if row[k] > row["datagrams"] - row["rejected"]:
            raise ContractError(f"{k} exceeds datagrams - rejected")
    return row


def total(rows):
    return {k: sum(r[k] for r in rows) for k in COUNTERS}
