#!/usr/bin/env python3
"""Checks that no container log of 5Tuple can be older than 7 days. Read-only. See docs/operations/log-retention.md.

python3 qa/privacy/log-age/check.py [--project NAME ...] [--limit HOURS] [--within HOURS] [--list | --gone FILE]

Docker deletes a log only together with its container, and no entry can be older than the container. So the age of the container
is the proof, also for a quiet service whose log never rotates. Log text is never read or printed.

A young container says nothing about the one it replaced. So --list prints the IDs of all containers before a replacement, and
--gone checks afterwards that none of them is left, under any name.

Exit code: 0 verified, 1 a log is overdue or due soon, 2 not verified.
"""
import argparse
import json
import re
import subprocess
import sys
from datetime import datetime, timedelta, timezone

MAX = 168  # hours, docs/architecture/privacy.md
DAILY, ACT, MARGIN = 24, 24, 24  # hours: until the next daily check, to act on it, and to verify or try again
SKEW = timedelta(minutes=1)
IMAGES = ("flowwatch", "5tuple")  # how images of this project begin, whatever started them
KEPT_HERE = ("json-file", "local")  # drivers whose files go with the container
OK, DUE, UNVERIFIED = range(3)
# Labels and states come from outside, so only these words are ever printed.
SERVICES = {"preflight", "history", "collector", "api", "proxy", "accounts", "clickhouse", "migrate", "provision", "maintain", "writer",
            "enable", "disable", "verify-gateway", "unverify-gateway"}
STATES = {"created", "running", "paused", "restarting", "exited", "removing", "dead"}
BLOCKED = "The pilot stays blocked until a person has also confirmed the copies that Docker does not know: forwarded logs, the host's journal, snapshots or backups of Docker's data, and output saved by hand."


class Unverified(Exception):
    """A reason without any output of Docker, which could hold names or addresses."""


def docker(*args):
    try:
        r = subprocess.run(["docker", *args], capture_output=True, text=True, timeout=30)
    except (OSError, subprocess.TimeoutExpired):
        raise Unverified("Docker did not answer") from None
    if r.returncode:
        raise Unverified(f"docker {args[0]} failed")
    return r.stdout


def moment(text):
    """A time of the Docker API, or None for its zero time."""
    at = datetime.fromisoformat(text)
    if at.tzinfo is None:
        raise ValueError("no time zone")
    return None if at.year == 1 else at.astimezone(timezone.utc)


def full(ids):
    """Whether these are complete container IDs. A shortened one could stand for another container."""
    return all(isinstance(i, str) and re.fullmatch("[0-9a-f]{64}", i) for i in ids)


def containers():
    """Every container of the engine, also stopped ones. One may vanish between the two questions, so they are repeated."""
    for last in (False, False, True):
        ids = docker("ps", "--all", "--quiet", "--no-trunc").split()
        if not ids:
            return []
        if not full(ids):
            raise Unverified("Docker listed something that is not a full container ID")
        try:
            found = json.loads(docker("inspect", "--type", "container", *ids))
            if len(set(ids)) != len(ids) or sorted(c["Id"] for c in found) != sorted(ids):
                raise Unverified("Docker described other containers than it listed")
            return found
        except Unverified:
            if last:
                raise


def judge(c, projects, now, limit, within):
    """What is wrong with one container, as (code, text), or None if it is not one of ours."""
    labels = c["Config"]["Labels"] or {}
    project, service = labels.get("com.docker.compose.project"), labels.get("com.docker.compose.service")
    if service not in SERVICES:
        service = "other service"
    if project not in projects:
        if not c["Config"]["Image"].startswith(IMAGES):
            return None
        return service, UNVERIFIED, "belongs to another project or to none. Name that project too, or find out what it is"
    if labels.get("com.docker.compose.oneoff") == "True":
        service += " (one-off)"
    created, state = moment(c["Created"]), c["State"]
    if state["Status"] not in STATES:
        return service, UNVERIFIED, "its state is not known to this check"
    times = [t for t in (moment(state["StartedAt"]), moment(state["FinishedAt"])) if t]
    if created is None or created > now + SKEW or any(t < created - SKEW or t > now + SKEW for t in times):
        return service, UNVERIFIED, "its dates contradict the clock"
    driver = c["HostConfig"]["LogConfig"]["Type"]
    if driver != "none" and driver not in KEPT_HERE:
        return service, UNVERIFIED, "its log goes to another place, which this check cannot see"
    left = created + limit - now
    hours = f"{(now - created) / timedelta(hours=1):.1f} h old" + ("" if state["Status"] == "running" else ", " + state["Status"])
    if state["Status"] in ("dead", "removing"):
        return service, DUE if left <= within else UNVERIFIED, f"{hours}, and Docker could not finish removing it"
    if driver == "none":
        return service, OK, "keeps no log"
    if left <= timedelta(0):
        return service, DUE, f"{hours}, OVERDUE"
    if left <= within:
        return service, DUE, f"{hours}, due in {left / timedelta(hours=1):.1f} h"
    return service, OK, hours


def check(projects, limit, within, before=(), clock=lambda: datetime.now(timezone.utc)):
    """All results, and the exit code. An overdue log counts before anything that could not be verified."""
    engine = moment(json.loads(docker("info", "--format", "{{json .SystemTime}}")))
    found, now = containers(), clock()
    if engine is None or abs(now - engine) > SKEW:
        raise Unverified("the clocks of Docker and of this program differ")
    rows = [r for r in (judge(c, projects, now, limit, within) for c in found) if r]
    others = len(found) - len(rows)
    rows += [("previous container", DUE, "still there, with its log") for c in found if c["Id"] in before]
    seen = {(c["Config"]["Labels"] or {}).get("com.docker.compose.project") for c in found}
    missing = [n for n, p in enumerate(projects, 1) if p not in seen]
    codes = {r[1] for r in rows} | ({UNVERIFIED} if missing else set())
    dates = [moment(c["Created"]) for c in found if (c["Config"]["Labels"] or {}).get("com.docker.compose.project") in projects and c["HostConfig"]["LogConfig"]["Type"] != "none"]
    last = min((d for d in dates if d), default=now) + limit - timedelta(hours=MARGIN)
    return sorted(rows), others, missing, "now" if last <= now else f"by {last:%Y-%m-%d %H:%M} UTC", DUE if DUE in codes else UNVERIFIED if UNVERIFIED in codes else OK


def hours(text):
    n = float(text)
    if not 0 <= n <= MAX:  # also refuses nan
        raise ValueError
    return timedelta(hours=n)


def previous(path):
    """The IDs that --list wrote. Anything else would prove nothing."""
    try:
        with open(path) as f:
            ids = f.read().split()
    except (OSError, UnicodeDecodeError):
        raise Unverified("the list of previous containers cannot be read") from None
    if not ids or not full(ids):
        raise Unverified("the list of previous containers is empty or damaged")
    return set(ids)


def main(argv):
    p = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    p.add_argument("--project", action="append", help="Compose project, can be repeated (flowwatch-private)")
    p.add_argument("--limit", type=hours, default=hours(MAX), help=f"longest age in hours, at most {MAX}")
    p.add_argument("--within", type=hours, default=hours(DAILY + ACT + MARGIN), help="fail this many hours before the limit (72)")
    both = p.add_mutually_exclusive_group()
    both.add_argument("--list", action="store_true", help="only print the IDs of the containers, for --gone")
    both.add_argument("--gone", metavar="FILE", help="also check that none of the containers in this list is left")
    a = p.parse_args(argv)
    projects = a.project or ["flowwatch-private"]
    try:
        if a.list:
            ids = [c["Id"] for c in containers() if (c["Config"]["Labels"] or {}).get("com.docker.compose.project") in projects]
            print("\n".join(ids))
            return OK if ids else UNVERIFIED
        before = previous(a.gone) if a.gone else ()
        rows, others, missing, last, code = check(projects, a.limit, a.within, before)
    except Unverified as e:
        print(f"NOT VERIFIED: {e}.")
        return UNVERIFIED
    except (KeyError, TypeError, ValueError, AttributeError):
        print("NOT VERIFIED: Docker's answer was not understood.")
        return UNVERIFIED
    for service, c, text in rows:
        print(f"{('ok', 'DUE', 'NOT VERIFIED')[c]:12} {service}: {text}")
    for n in missing:
        print(f"{'NOT VERIFIED':12} project {n} of those named: no containers. Is the name right?")
    if before:
        print(f"{len(before)} previous containers were looked for.")
    print(f"{others} other containers on this Docker engine were not checked.")
    print("Docker's logs: " + ("VERIFIED", "DUE", "NOT VERIFIED")[code] + ".")
    print(f"Replace the containers and check again {last}. Stopping them does not delete their logs.")
    print(BLOCKED)
    return code


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
