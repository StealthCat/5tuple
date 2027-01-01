#!/usr/bin/env python3
"""Checks that no container log of 5Tuple can be older than 7 days. Read-only. See docs/operations/log-retention.md.

python3 qa/privacy/log-age/check.py [--project NAME ...] [--limit HOURS] [--within HOURS]

Docker deletes a log only together with its container, and no entry can be older than the container. So the age of the container
is the proof, also for a quiet service whose log never rotates. Log text is never read or printed.

Exit code: 0 verified, 1 a log is overdue or due soon, 2 not verified.
"""
import argparse
import json
import subprocess
import sys
from datetime import datetime, timedelta, timezone

MAX = 168  # hours, docs/architecture/privacy.md
SKEW = timedelta(minutes=1)
IMAGES = "flowwatch-private/"
KEPT_HERE = ("json-file", "local")  # drivers whose files go with the container
OK, DUE, UNVERIFIED = range(3)
NOT_COVERED = "Not covered: log forwarding outside Docker, the host's journal, snapshots or backups of Docker's data, and output saved by hand."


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


def containers():
    """Every container of the engine, also stopped ones. One may vanish between the two questions, so they are repeated."""
    for last in (False, False, True):
        ids = docker("ps", "--all", "--quiet", "--no-trunc").split()
        if not ids:
            return []
        try:
            found = json.loads(docker("inspect", "--type", "container", *ids))
            if len(found) != len(ids):
                raise Unverified("Docker left out a container")
            return found
        except Unverified:
            if last:
                raise


def judge(c, projects, now, limit, within):
    """What is wrong with one container, as (code, text), or None if it is not one of ours."""
    labels = c["Config"]["Labels"] or {}
    project, service = labels.get("com.docker.compose.project"), labels.get("com.docker.compose.service", "unnamed")
    if project not in projects:
        if not c["Config"]["Image"].startswith(IMAGES):
            return None
        return service, UNVERIFIED, "belongs to another project, so name that one too, or remove the container"
    created, state = moment(c["Created"]), c["State"]
    times = [t for t in (moment(state["StartedAt"]), moment(state["FinishedAt"])) if t]
    if created is None or created > now + SKEW or any(t < created - SKEW or t > now + SKEW for t in times):
        return service, UNVERIFIED, "its dates contradict the clock"
    driver = c["HostConfig"]["LogConfig"]["Type"]
    if driver != "none" and driver not in KEPT_HERE:
        return service, UNVERIFIED, "its log goes to another place, which this check cannot see"
    left = created + limit - now
    hours = f"{(now - created) / timedelta(hours=1):.1f} h old"
    if state["Status"] in ("dead", "removing"):
        return service, DUE if left <= within else UNVERIFIED, f"{hours}, and Docker could not finish removing it"
    if driver == "none":
        return service, OK, "keeps no log"
    if left <= timedelta(0):
        return service, DUE, f"{hours}, OVERDUE"
    if left <= within:
        return service, DUE, f"{hours}, due in {left / timedelta(hours=1):.1f} h"
    return service, OK, hours


def check(projects, limit, within, clock=lambda: datetime.now(timezone.utc)):
    """All results, and the exit code. An overdue log counts before anything that could not be verified."""
    engine = moment(json.loads(docker("info", "--format", "{{json .SystemTime}}")))
    found, now = containers(), clock()
    if engine is None or abs(now - engine) > SKEW:
        raise Unverified("the clocks of Docker and of this program differ")
    rows = sorted(r for r in (judge(c, projects, now, limit, within) for c in found) if r)
    seen = {(c["Config"]["Labels"] or {}).get("com.docker.compose.project") for c in found}
    missing = [p for p in projects if p not in seen]
    codes = {r[1] for r in rows} | ({UNVERIFIED} if missing else set())
    return rows, missing, DUE if DUE in codes else UNVERIFIED if UNVERIFIED in codes else OK


def hours(text):
    n = float(text)
    if not 0 <= n <= MAX:  # also refuses nan
        raise ValueError
    return timedelta(hours=n)


def main(argv):
    p = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    p.add_argument("--project", action="append", help="Compose project, can be repeated (flowwatch-private)")
    p.add_argument("--limit", type=hours, default=hours(MAX), help=f"longest age in hours, at most {MAX}")
    p.add_argument("--within", type=hours, default=hours(48), help="fail this many hours before the limit (48)")
    a = p.parse_args(argv)
    try:
        rows, missing, code = check(a.project or ["flowwatch-private"], a.limit, a.within)
    except Unverified as e:
        print(f"NOT VERIFIED: {e}.")
        return UNVERIFIED
    except (KeyError, TypeError, ValueError, AttributeError):
        print("NOT VERIFIED: Docker's answer was not understood.")
        return UNVERIFIED
    for service, c, text in rows:
        print(f"{('ok', 'DUE', 'NOT VERIFIED')[c]:12} {service}: {text}")
    for name in missing:
        print(f"{'NOT VERIFIED':12} project {name}: no containers. Is the name right?")
    print(("VERIFIED", "DUE: recreate the containers now, then check again", "NOT VERIFIED")[code] + f". {len(rows)} containers.")
    print(NOT_COVERED)
    return code


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
