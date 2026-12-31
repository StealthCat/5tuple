#!/usr/bin/env python3
"""FlowWatch lab: black-box validation of a collector on loopback. See README.md."""
import argparse
import json
import os
import platform
import shlex
import shutil
import subprocess
import sys
import unittest
from datetime import datetime, timezone

LAB = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(LAB)
sys.path.insert(0, LAB)
from flowlab.checks import Lab, addresses  # noqa: E402
from flowlab.targets import ComposeTarget, ProcessTarget, TargetError  # noqa: E402

COMPOSE_NAMES = [os.path.join(d, n) for d in ("", "collector")
                 for n in ("compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml")]


def output(*cmd):
    try:
        return subprocess.run(cmd, cwd=ROOT, capture_output=True, text=True, timeout=20, check=True).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return None


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--compose-file", help="Compose file with the `collector` service (default: search the repo)")
    p.add_argument("--command", help="test a local collector binary instead of Compose (partial coverage)")
    p.add_argument("--stub", action="store_true", help="run Compose checks against the stand-in, not FlowWatch")
    p.add_argument("--interval", type=int, default=3, help="window length in seconds, minimum 2 (default 3)")
    p.add_argument("--skip-self-test", action="store_true")
    p.add_argument("--report", help="write a JSON report here")
    a = p.parse_args()
    if a.interval < 2:
        p.error("--interval must be at least 2")
    if sum(map(bool, (a.compose_file, a.command, a.stub))) > 1:
        p.error("choose one of --compose-file, --command and --stub")
    if not sys.platform.startswith("linux"):
        p.error("the lab needs Linux")

    report = {
        "utc": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "commit": output("git", "rev-parse", "HEAD"),
        "dirty": bool(output("git", "status", "--porcelain")),
        "environment": {"kernel": platform.release(), "arch": platform.machine(),
                        "python": platform.python_version(),
                        "docker": output("docker", "version", "--format", "{{.Server.Version}}"),
                        "compose": output("docker", "compose", "version", "--short")},
        "self_test": "SKIPPED", "integration": "UNTESTED", "checks": [],
    }
    print(json.dumps({k: report[k] for k in ("commit", "dirty", "environment")}, indent=2), flush=True)

    failed = False
    if not a.skip_self_test:
        print("\nHarness self-test (stand-in collector, not FlowWatch)", flush=True)
        suite = unittest.defaultTestLoader.discover(os.path.join(LAB, "tests"), top_level_dir=LAB)
        ok = unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful()
        report["self_test"] = "PASS" if ok else "FAIL"
        failed = not ok

    bind, exporter, _ = addresses()
    settings = {"FLOWWATCH_BIND": bind, "FLOWWATCH_EXPORTER": exporter, "FLOWWATCH_INTERVAL": f"{a.interval}s"}
    compose = a.compose_file or (os.path.join(LAB, "stub", "compose.yaml") if a.stub else next(
        (f for n in COMPOSE_NAMES if os.path.isfile(f := os.path.join(ROOT, n))), None))
    reason, target = None, None
    if a.command:
        target = ProcessTarget(shlex.split(a.command), settings)
    elif not compose:
        reason = "no collector Compose file in this checkout"
    elif not shutil.which("docker") or not report["environment"]["docker"]:
        reason = "no reachable Docker daemon"
    else:
        target = ComposeTarget(compose, settings)

    subject = "stand-in" if a.stub else "collector"
    if target:
        print(f"\nBlack-box run: {subject}, {target.kind} {target.describe()}", flush=True)
        lab = Lab(target, a.interval, say=lambda s: print(s, flush=True))
        try:
            lab.run()
        except (TargetError, OSError) as e:
            reason = f"lab could not finish: {e}"
        report["checks"] = lab.results
        report["target"] = target.describe()
        states = {c["status"] for c in lab.results}
        state = "FAIL" if "FAIL" in states else "UNTESTED" if reason else "PARTIAL" if "UNTESTED" in states else "PASS"
        # A stand-in result must never read as an integration result.
        report["stub_run" if a.stub else "integration"] = state
        failed |= state == "FAIL"
        if a.stub:
            reason = reason or "the stand-in was tested, not FlowWatch"
    if reason:
        report["reason"] = reason

    if a.report:
        with open(a.report, "w") as f:
            json.dump(report, f, indent=2)
            f.write("\n")
    print(f"\nself-test: {report['self_test']}")
    if a.stub:
        print(f"stand-in run: {report.get('stub_run', 'UNTESTED')}")
    print(f"integration: {report['integration']}" + (f" ({reason})" if reason else ""))
    if failed:
        return 1
    if a.stub:
        return 0 if report.get("stub_run") == "PASS" else 2
    return 0 if report["integration"] == "PASS" else 2


if __name__ == "__main__":
    sys.exit(main())
