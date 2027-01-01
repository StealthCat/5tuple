"""Black-box checks. They see only datagrams in, stdout/stderr, exit codes and sockets."""
import base64
import os
import re
import socket
import time
from collections import Counter
from typing import NamedTuple

from . import scenarios as sc
from .contract import COUNTERS, ContractError, parse_row, parse_time, total
from .ipfix import message
from .targets import TargetError

PORT = 2055
SECTIONS = ("startup", "decode", "windows", "runtime", "stop")


class Unverified(TargetError):
    """What was seen does not show whose sockets these are. Never to be read as `no sockets`."""


class Changed(Unverified):
    """The target opened or closed something while it was being looked at."""


class Sock(NamedTuple):
    """One socket. The inode tells apart sockets that share an address and port."""
    proto: str
    family: int
    addr: str  # hex, as in /proc
    port: int
    uid: str
    inode: str
    holders: int = 0  # processes of the target that hold it, if they can be seen

    def same(self):
        return self[:6]


def unique(items):
    """Every socket once. One identity in two places is a contradiction, whichever was read first."""
    found = {}
    for s in items:
        if found.setdefault(s.inode, s) != s:
            raise Unverified("one socket was seen in two places")
    return list(found.values())


def parse_table(text, proto, family):
    """UDP sockets or TCP listeners from the text of a /proc/net file. Anything unexpected is an error."""
    lines = text.split("\n")
    if "local_address" not in lines[0] or lines[-1]:
        raise Unverified(f"the {proto} table for IPv{family} is cut off")
    end = r"([0-9A-F]{%d}):([0-9A-F]{4})" % (8 if family == 4 else 32)
    # number, local and remote end, one of the kernel's states 01 to 0D, queues, timer, retransmits, user, timeout, inode
    line_format = re.compile(rf"\s*\d+: {end} {end} (0[1-9A-D]) \S+ \S+ \S+\s+(\d+)\s+\d+ (\d+)(?: .*)?", re.ASCII)
    everything, wanted = [], set()
    for line in lines[1:-1]:
        m = line_format.fullmatch(line)
        if not m:
            raise Unverified(f"the {proto} table for IPv{family} has an unreadable line")
        addr, port, _, _, state, uid, inode = m.groups()
        listed = proto == "udp" or state == "0A"
        if inode != "0":  # closing TCP connections have none
            everything.append(Sock(proto, family, addr, int(port, 16), uid, inode))
            if listed:
                wanted.add(inode)
        elif listed:
            raise Unverified(f"a {proto} socket for IPv{family} has no identity")
    return [s for s in unique(everything) if s.inode in wanted]


def sockets(pid="self"):
    """All (udp, tcp-listen) sockets in a process's network namespace."""
    found = []
    for proto in ("udp", "tcp"):
        items = []
        for family, name in ((4, proto), (6, proto + "6")):
            try:
                with open(f"/proc/{pid}/net/{name}") as f:
                    items += parse_table(f.read(), proto, family)
            except FileNotFoundError:
                if family == 4 or not os.path.exists(f"/proc/{pid}/net/udp"):
                    raise Unverified(f"no {proto} table") from None  # only IPv6 may be switched off
            except OSError as e:
                raise Unverified(f"the {proto} table cannot be read: {e.strerror}") from None
        found.append(items)
    unique(found[0] + found[1])
    return found


def started(pid):
    """A process's start time, which shows that a PID still means the same process."""
    with open(f"/proc/{pid}/stat") as f:
        return f.read().rpartition(")")[2].split()[19]


def held(pid):
    """{(pid, start time): inodes of its sockets} for a process and all its children."""
    found, todo = {}, [pid]
    while todo:
        pid = todo.pop()
        try:
            inodes = set()
            for fd in os.listdir(f"/proc/{pid}/fd"):
                try:
                    inodes.update(re.findall(r"^socket:\[(\d+)\]$", os.readlink(f"/proc/{pid}/fd/{fd}")))
                except FileNotFoundError:
                    raise Changed("a descriptor was closed meanwhile") from None
            for task in os.listdir(f"/proc/{pid}/task"):
                with open(f"/proc/{pid}/task/{task}/children") as f:
                    todo += f.read().split()
            found[pid, started(pid)] = frozenset(inodes)
        except (FileNotFoundError, ProcessLookupError):
            if os.path.exists(f"/proc/{pid}/stat"):
                raise Unverified("the children of the target cannot be listed") from None
            raise Changed("a process of the target ended meanwhile") from None
        except PermissionError:
            raise Unverified("the descriptors of the target cannot be read") from None
    return found


def count(items):
    """Sockets by kind, for messages. Addresses and ports stay out of them."""
    kinds = Counter(f"{s.proto.upper()}/IPv{s.family}" for s in items)
    return ", ".join(f"{n} {kind}" for kind, n in sorted(kinds.items()))


def bind_problems(udp, addr, uids=None):
    """Why these are not exactly one UDP socket at `addr`. Empty if they are."""
    mine = [s for s in udp if (s.family, s.addr, s.port) == (4, addr, PORT)]
    other = [s for s in udp if s not in mine]
    found = []
    if not mine:
        found.append("no socket at the configured address and port")
    if len(mine) > 1:
        found.append(f"{len(mine)} sockets share the configured address and port")
    if uids is not None and any(s.uid not in uids for s in mine):
        found.append("the socket at the configured address was opened by another user")
    if any(s.holders > 1 for s in mine):
        found.append("several processes hold the configured socket")
    if other:
        wild = sum(not s.addr.strip("0") for s in other)
        found.append(f"further sockets: {count(other)}" + (f", {wild} on a wildcard address" if wild else ""))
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
        """(udp, tcp-listen) sockets that the collector must answer for, and its user IDs if it is a container.

        A local process and its children: every socket they hold now, whoever opened it.

        A container: every socket that is new in the host's namespace. Its descriptors
        cannot be read, so an unrelated new socket counts as well. Nothing here may excuse
        one: a cgroup or user ID tells who opened a socket, not who holds it now. Sockets
        from before the start are left out, so one that is handed to the collector later
        is not seen.
        """
        if self.t.kind == "process":
            pid = str(self.t.pid())
            before, found = held(pid), sockets(pid)
            if held(pid) != before:
                raise Changed("the sockets of the target changed meanwhile")
            holders = Counter(i for inodes in before.values() for i in inodes)
            return [[s._replace(holders=holders[s.inode]) for s in items if s.inode in holders] for items in found] + [None]
        before = self.identity()
        found = sockets(before[1])
        if self.identity() != before:
            raise Unverified("the container changed meanwhile")
        known = {s.same() for items in self.base for s in items}
        return [[s for s in items if s.same() not in known] for items in found] + [before[-1]]

    def identity(self):
        """Which start of which container this is, and the user IDs of its main process.

        Those are only used to refuse a socket, never to accept one.
        """
        info = self.t.inspect()
        if info["HostConfig"]["NetworkMode"] != "host":
            raise Unverified("the container is not in the host network")
        pid = info["State"]["Pid"]
        try:
            start = started(pid)
            with open(f"/proc/{pid}/status") as f:
                uids = re.search(r"^Uid:\s+(\d+)\s+(\d+)\s+(\d+)\s+(\d+)$", f.read(), re.M)
        except OSError:
            raise Unverified("the container has no running process") from None
        if not uids:
            raise Unverified("the user of the container cannot be read")
        return info["Id"], pid, info["State"]["StartedAt"], start, uids.groups()

    def await_socket(self):
        """Why the collector is not listening on UDP 2055 after 15 s, or None if it is.

        This only waits. Whether the sockets are right is judged afterwards, once, without another try.
        """
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            if not self.t.running():
                return "it exited"
            try:
                if any(s.port == PORT for s in self.target_sockets()[0]):
                    return None
            except Changed:
                pass  # still starting
            except Unverified as e:
                if self.t.running():
                    return f"unverified: {e}"
            time.sleep(0.05)
        return "not listening after 15 s"

    def socket_problems(self):
        """(UDP, TCP) problems of one look at the sockets."""
        try:
            udp, tcp, uids = self.target_sockets()
            return bind_problems(udp, hex_addr(self.bind), uids), [count(tcp)] if tcp else []
        except (Unverified, OSError) as e:
            why = f"unverified: {e if isinstance(e, Unverified) else e.strerror}"
            return [why], [why]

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
        udp, tcp = self.socket_problems()
        self.check("runtime: binds only the configured address on UDP 2055", not udp, "; ".join(udp))
        ports = []
        if self.t.kind == "compose":
            info = self.t.inspect()
            ports = [k for k, v in (info["NetworkSettings"].get("Ports") or {}).items() if v and "tcp" in k]
        self.check("runtime: no web or other TCP listener", not tcp and not ports,
                   "; ".join(tcp + [f"{len(ports)} published ports"] * bool(ports)))

        if self.t.kind == "compose":
            try:
                uids = self.identity()[-1]
            except Unverified:
                uids = "0"  # unknown, so not shown to be unprivileged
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
        if not self.check("stop: UDP socket is released", self.clear(), "UDP port 2055 is still in use"):
            return  # the guard from before the first start holds for this one too
        self.t.start()
        why = self.await_socket()
        if not self.check("restart: collector comes back", why is None, why):
            return
        udp, tcp = self.socket_problems()
        self.check("restart: binds only the configured address on UDP 2055", not udp, "; ".join(udp))
        self.check("restart: no TCP listener", not tcp, "; ".join(tcp))
        self.exchange("restart: template cache starts empty, then recovers", [
            (sc.OK, message(220, sc.v4_data(1))),
            (sc.OK, message(220, sc.v4_template(), sc.v4_data(2))),
        ], dict(datagrams=2, missing_template=1, templates=1, records=1, ipv4=1, octets=2))
        code, _ = self.t.stop()
        self.check("restart: second stop is clean too", code == 0 and self.clear(), f"exit {code}, or UDP port 2055 still in use")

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

    def clear(self):
        """Nobody uses UDP 2055: on any address, or only on ours if self-tests share the host."""
        return not (self.exclusive and any(s.port == PORT for s in sockets()[0])) and self.port_free()

    def run(self):
        if not self.clear():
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
            why = self.await_socket()
            if self.check("startup: listens with valid settings", why is None,
                          f"{why}\n{self.t.logs()[1].decode(errors='replace')[-500:]}".strip()):
                for name in ("decode", "windows", "runtime", "stop"):
                    if name in self.sections:
                        getattr(self, name)()
                self.output()
        finally:
            for s in self.senders.values():
                s.close()
            left = self.t.cleanup()
        self.check("cleanup: nothing left behind", not left and self.clear(), left or "port still in use")
        return self.results
