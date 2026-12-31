"""Black-box checks. They see only datagrams in, stdout/stderr, exit codes and sockets."""
import base64
import os
import re
import socket
import time

from . import scenarios as sc
from .contract import COUNTERS, ContractError, parse_row, parse_time, total
from .ipfix import message
from .targets import TargetError

PORT = 2055
SECTIONS = ("startup", "decode", "windows", "runtime", "stop")


def sockets(pid="self", inodes=None):
    """(udp, tcp-listen) sockets in a process's network namespace, as (hex address, port).

    With `inodes`, only those sockets; used to single out one process.
    """
    found = []
    for proto, state in (("udp", None), ("tcp", "0A")):
        items = set()
        for fam in ("", "6"):
            try:
                with open(f"/proc/{pid}/net/{proto}{fam}") as f:
                    lines = f.read().splitlines()[1:]
            except FileNotFoundError:
                continue
            for line in lines:
                cols = line.split()
                addr, port = cols[1].split(":")
                if state in (None, cols[3]) and (inodes is None or cols[9] in inodes):
                    items.add((addr, int(port, 16)))
        found.append(items)
    return found


def socket_inodes(pid):
    found = set()
    for fd in os.listdir(f"/proc/{pid}/fd"):
        try:
            found.update(re.findall(r"^socket:\[(\d+)\]$", os.readlink(f"/proc/{pid}/fd/{fd}")))
        except FileNotFoundError:
            pass
    return found


def hex_addr(ip):
    return socket.inet_aton(ip)[::-1].hex().upper()  # /proc order on little-endian hosts


def addresses(net=0):
    """(listener, allowed exporter, stranger)"""
    return tuple(f"127.0.{net}.{host}" for host in (1, 2, 3))


class Lab:
    def __init__(self, target, interval, sections=SECTIONS, say=print, net=0):
        """`net` picks 127.0.<net>.x. Nonzero values let self-tests run side by side."""
        self.bind, self.exporter, self.stranger = addresses(net)
        self.exclusive = net == 0
        self.t, self.interval, self.sections, self.say = target, interval, sections, say
        self.results = []
        self.senders = {}

    # -- plumbing -----------------------------------------------------------
    def check(self, name, ok, detail="", status=None):
        status = status or ("PASS" if ok else "FAIL")
        self.results.append({"check": name, "status": status, "detail": "" if ok else str(detail)})
        self.say(f"  {status:8} {name}" + (f"\n           {detail}" if status != "PASS" and detail else ""))
        return ok

    def send(self, sends):
        for who, data in sends:
            self.senders[who].sendto(data, (self.bind, PORT))
            time.sleep(0.002)

    def lines(self):
        """Complete stdout lines so far."""
        return self.t.logs()[0].decode(errors="replace").split("\n")[:-1]

    def rows(self, start=0):
        return [parse_row(x) for x in self.lines()[start:]]

    def wait_row(self, count=1):
        """Wait for `count` windows closing after now, so everything sent is reported."""
        time.sleep(0.3)
        goal = len(self.lines()) + count
        deadline = time.monotonic() + (count + 1) * self.interval + 5
        while len(self.lines()) < goal:
            if time.monotonic() > deadline:
                raise ContractError("no summary row within the expected window")
            if not self.t.running():
                raise ContractError("collector exited unexpectedly")
            time.sleep(0.1)

    def exchange(self, name, sends, expected):
        start = len(self.lines())
        self.send(sends)
        try:
            self.wait_row()
            got = total(self.rows(start))
        except ContractError as e:
            return self.check(name, False, e)
        want = {k: expected.get(k, 0) for k in COUNTERS}
        diff = {k: f"expected {want[k]}, got {got[k]}" for k in COUNTERS if want[k] != got[k]}
        return self.check(name, not diff, diff)

    def target_sockets(self):
        """Sockets the collector opened: its own, or for a container, all new in its namespace."""
        pid = self.t.pid()
        if self.t.kind == "process":
            return sockets(pid, socket_inodes(pid))
        return [now - then for now, then in zip(sockets(pid), self.base)]

    def await_socket(self):
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            if not self.t.running():
                break
            try:
                if any(p == PORT for _, p in self.target_sockets()[0]):
                    return True
            except OSError:
                pass
            time.sleep(0.05)
        return False

    # -- sections -----------------------------------------------------------
    def startup(self):
        good = self.t.settings
        cases = [(f"missing {k}", {x: v for x, v in good.items() if x != k}) for k in good]
        cases += [(f"empty {k}", {**good, k: ""}) for k in good]
        cases += [(f"{k}={v}", {**good, k: v}) for k, v in (
            ("FLOWWATCH_BIND", "0.0.0.0"), ("FLOWWATCH_BIND", "::"),
            ("FLOWWATCH_EXPORTER", "127.0.0.0/8"), ("FLOWWATCH_EXPORTER", "exporter.invalid"),
            ("FLOWWATCH_INTERVAL", "soon"), ("FLOWWATCH_INTERVAL", "0s"), ("FLOWWATCH_INTERVAL", "-5s"))]
        for name, settings in cases:
            code, out = self.t.try_start(settings)
            why = "kept running" if code is None else f"exit code {code}, {len(out)} stdout bytes"
            self.check(f"startup: refuses {name}", code not in (None, 0) and not out.strip(), why)

    def decode(self):
        for s in sc.DECODE:
            self.exchange(f"decode: {s.name}", s.sends, s.expected)

    def windows(self):
        self.exchange("windows: idle window is all zero", [], {})
        start = len(self.lines())
        d = 200
        self.send([(sc.OK, message(d, sc.v4_template()))])
        try:
            for _ in range(3):
                self.send([(sc.OK, message(d, sc.v4_data(5, 6)))] * 4)
                self.wait_row()
            self.wait_row()
            rows = self.rows(start)
        except ContractError as e:
            self.check("windows: counts over several windows", False, e)
            return
        got = total(rows)
        busy = sum(1 for r in rows if r["records"])
        self.check("windows: counts over several windows",
                   (got["datagrams"], got["records"], got["octets"], got["templates"]) == (13, 24, 132, 1)
                   and busy >= 3, f"{busy} busy windows, totals {got}")
        self.check("windows: each row is independent, not cumulative",
                   all(r["records"] <= 8 for r in rows), [r["records"] for r in rows])
        slack = max(0.5, self.interval * 0.1)
        self.check("windows: duration matches the interval",
                   all(abs(r["seconds"] - self.interval) <= slack for r in rows), [r["seconds"] for r in rows])
        ends = [parse_time(r["end_utc"]) for r in rows]
        # One second of tolerance: v1 permits whole-second timestamps.
        self.check("windows: end times are contiguous",
                   all(abs(b - a - r["seconds"]) <= 1.1 for a, b, r in zip(ends, ends[1:], rows[1:])), ends)
        self.check("windows: end time is current", abs(time.time() - ends[-1]) <= self.interval + 2, ends[-1])

    def runtime(self):
        new, extra = self.target_sockets()
        self.check("runtime: binds only the configured address on UDP 2055",
                   new == {(hex_addr(self.bind), PORT)}, f"new UDP sockets {sorted(new)}")
        ports = []
        if self.t.kind == "compose":
            info = self.t.inspect()
            ports = [k for k, v in (info["NetworkSettings"].get("Ports") or {}).items() if v and "tcp" in k]
        self.check("runtime: no web or other TCP listener", not extra and not ports, f"{sorted(extra)} {ports}")

        if self.t.kind == "compose":
            with open(f"/proc/{self.t.pid()}/status") as f:
                uids = re.search(r"^Uid:\s+(.*)$", f.read(), re.M).group(1).split()
            host = info["HostConfig"]
            self.check("runtime: non-root and unprivileged",
                       "0" not in uids and not host["Privileged"], f"uids {uids}, privileged {host['Privileged']}")
            log = host["LogConfig"]
            opts = log.get("Config") or {}
            bounded = log["Type"] == "local" or (
                log["Type"] == "json-file" and opts.get("max-size", "-1") not in ("-1", "0"))
            self.check("runtime: container log size is bounded", bounded, log)
        else:
            for name in ("non-root and unprivileged", "container log size is bounded"):
                self.check(f"runtime: {name}", False, "needs the compose target", "UNTESTED")

        before = self.t.logs()[1].count(b"\n")
        bad = sc.malformed_messages(210)
        sends = [(sc.OK, bad[i % len(bad)]) for i in range(200)]
        sends += [(sc.WRONG, bad[2])] * 200 + [(sc.OK, message(211, sc.v4_data(1)))] * 200
        self.exchange("runtime: counts 600 bad datagrams exactly", sends,
                      dict(datagrams=600, invalid=200, rejected=200, missing_template=200))
        grown = self.t.logs()[1].count(b"\n") - before
        self.check("runtime: bad traffic does not flood stderr", grown <= 30, f"{grown} stderr lines for 600 datagrams")

    def stop(self):
        try:
            self.wait_row()
            start = len(self.lines())
            self.send([(sc.OK, message(220, sc.v4_template(), sc.v4_data(9)))])
            time.sleep(0.2)
            code, took = self.t.stop()
            rows = self.rows(start)
            got = total(rows)
            self.check("stop: final partial row is flushed",
                       bool(rows) and got["records"] == 1 and got["octets"] == 9
                       and rows[-1]["seconds"] < self.interval * 0.95,
                       f"{len(rows)} rows, records {got['records']}, seconds {[r['seconds'] for r in rows]}")
        except ContractError as e:
            self.check("stop: final partial row is flushed", False, e)
            if not self.t.running():
                return
            code, took = self.t.stop()
        self.check("stop: exits 0 on SIGTERM within 10 s", code == 0 and took < 10, f"exit {code} after {took:.1f}s")
        self.check("stop: UDP socket is released", self.port_free(), "address still in use")
        self.t.start()
        if not self.check("restart: collector comes back", self.await_socket(), "not listening after 15 s"):
            return
        self.exchange("restart: template cache starts empty, then recovers", [
            (sc.OK, message(220, sc.v4_data(1))),
            (sc.OK, message(220, sc.v4_template(), sc.v4_data(2))),
        ], dict(datagrams=2, missing_template=1, templates=1, records=1, ipv4=1, octets=2))
        code, _ = self.t.stop()
        self.check("restart: second stop is clean too", code == 0 and self.port_free(), f"exit {code}")

    def output(self):
        """Whole-run checks over everything the collector wrote."""
        if self.t.running() and not self.lines():
            try:
                self.wait_row()
            except ContractError:
                pass  # reported below as empty output
        out, err = self.t.logs()
        text = out.decode(errors="replace")
        bad = []
        for i, line in enumerate(text.splitlines(), 1):
            try:
                parse_row(line)
            except ContractError as e:
                bad.append(f"line {i}: {e}")
        self.check("output: every stdout line is a valid v1 row",
                   bool(text) and text.endswith("\n") and not bad, bad[:5] or "empty or truncated output")
        logs = (out + b"\n" + err).decode(errors="replace").lower()
        leaks = {a for a in sc.LOGGED_ADDRESSES if a in logs}
        leaks |= set(re.findall(r"(?<![\d.])(?:\d{1,3}\.){3}\d{1,3}(?![\d.])", logs))
        self.check("output: no addresses in normal logs", not leaks, sorted(leaks))
        forms = [f for c in sc.LOGGED_BYTES for f in (c.decode(), c.hex(), c.hex(" "), base64.b64encode(c)[:-4].decode())]
        found = [f for f in forms if f.lower() in logs]
        self.check("output: no packet contents in normal logs", not found, found)

    # -- run ----------------------------------------------------------------
    def port_free(self):
        try:
            with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
                s.bind((self.bind, PORT))
            return True
        except OSError:
            return False

    def run(self):
        if self.exclusive and any(p == PORT for _, p in sockets()[0]) or not self.port_free():
            raise TargetError("UDP port 2055 is already in use; refusing to run on this host")
        try:
            for who, addr in ((sc.OK, self.exporter), (sc.WRONG, self.stranger)):
                self.senders[who] = s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                s.bind((addr, 0))
            self.t.prepare()
            if "startup" in self.sections:
                self.startup()
            self.base = sockets()
            self.t.start()
            if self.check("startup: listens with valid settings", self.await_socket(),
                          self.t.logs()[1].decode(errors="replace")[-500:] or "not listening after 15 s"):
                for name in ("decode", "windows", "runtime", "stop"):
                    if name in self.sections:
                        getattr(self, name)()
                self.output()
        finally:
            for s in self.senders.values():
                s.close()
            left = self.t.cleanup()
        self.check("cleanup: nothing left behind", not left and self.port_free(), left or "port still in use")
        return self.results
