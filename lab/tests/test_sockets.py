"""Does the lab judge sockets correctly? Generated tables for what this host cannot or must not open,
real loopback sockets for what a local process does."""
import io
import os
import socket
import sys
import tempfile
import threading
import unittest
from concurrent.futures import ThreadPoolExecutor
from unittest.mock import Mock, patch

from flowlab import checks
from flowlab.checks import Lab, Sock, Unverified, addresses, bind_problems, parse_table
from flowlab.targets import ProcessTarget, TargetError

STUB = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "stub", "collector.py")
HEADER = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
LOOPBACK, LOOPBACK6 = "0100007F", "0" * 24 + "01000000"
BIND, LISTENER = "runtime: binds only the configured address on UDP 2055", "runtime: no web or other TCP listener"


def row(inode, addr=LOOPBACK, port=2055, state="07", uid=65532):
    return f"  10: {addr}:{port:04X} {'0' * len(addr)}:0000 {state} 00000000:00000000 00:00000000 00000000 {uid:5} 0 {inode} 2 0 0\n"


def udp(inode, addr=LOOPBACK, port=2055, family=4, uid="65532", holders=0):
    return Sock("udp", family, addr, port, uid, str(inode), holders)


def tcp(inode, addr=LOOPBACK, family=4):
    return Sock("tcp", family, addr, 40000, "65532", str(inode))


class Tables(unittest.TestCase):
    def test_keeps_sockets_that_share_an_address_and_port(self):
        self.assertEqual(parse_table(HEADER + row(1) + row(2), "udp", 4), [udp(1), udp(2)])

    def test_all_udp_states_but_only_tcp_listeners(self):
        text = HEADER + row(1, state="07") + row(2, state="01") + row(3, state="0A")
        self.assertEqual(len(parse_table(text, "udp", 4)), 3)
        self.assertEqual([s.inode for s in parse_table(text, "tcp", 4)], ["3"])

    def test_ipv6(self):
        self.assertEqual(parse_table(HEADER + row(1, LOOPBACK6), "udp", 6), [udp(1, LOOPBACK6, family=6)])

    def test_bad_evidence_is_refused(self):
        good = HEADER + row(1)
        for name, text, family in (("empty", "", 4), ("cut off", good[:-1], 4), ("cut off inside a line", good[:-30] + "\n", 4), ("no header", row(1), 4),
                                   ("no identity", HEADER + row(0), 4), ("wrong family", good, 6), ("no inode", HEADER + row("x"), 4)):
            with self.subTest(name), self.assertRaises(Unverified):
                parse_table(text, "udp", family)

    def test_one_identity_in_two_places_is_refused(self):
        """In either order, and also between a listener and a connection or between two tables."""
        here, wild = row(1), row(1, "00000000")
        for name, text, proto in (("configured first", here + wild, "udp"), ("wildcard first", wild + here, "udp"),
                                  ("other user", here + row(1, uid=0), "udp"), ("listener and connection", row(1, state="0A") + row(1, port=9, state="01"), "tcp")):
            with self.subTest(name), self.assertRaisesRegex(Unverified, "two places"):
                parse_table(HEADER + text, proto, 4)
        self.assertEqual(len(parse_table(HEADER + here + here, "udp", 4)), 1, "the same row read twice is one socket")
        with patch.object(checks, "parse_table", side_effect=lambda text, proto, family: [Sock(proto, family, "", 1, "0", "1")] if family == 4 else []), \
                patch.object(checks, "open", lambda *a: open(os.devnull), create=True), self.assertRaisesRegex(Unverified, "two places"):
            checks.sockets(7)

    def test_malformed_fields_are_refused(self):
        good = row(1, state="0A")
        for name, old, new in (("state", " 0A ", " 0? "), ("unknown state", " 0A ", " 0E "), ("short state", " 0A ", " A "), ("state case", " 0A ", " 0a "),
                               ("address", "0100007F:", "010000ZF:"), ("address sign", "0100007F:", "+100007F:"), ("address length", "0100007F:", "0100007:"),
                               ("port", ":0807", ":08G7"), ("port sign", ":0807", ":+807"), ("port length", ":0807", ":00807"), ("port prefix", ":0807", ":0x07"),
                               ("remote end", "00000000:0000 0A", "00000000 0A"), ("user", "65532", "-5532"), ("number", "  10:", "  x:")):
            for proto in ("udp", "tcp"):
                with self.subTest(name, proto=proto):
                    self.assertIn(old, good)
                    with self.assertRaises(Unverified) as e:
                        parse_table(HEADER + good.replace(old, new, 1), proto, 4)
                    self.assertEqual(str(e.exception), f"the {proto} table for IPv4 has an unreadable line")

    def test_closing_connections_have_no_identity(self):
        self.assertEqual(parse_table(HEADER + row(0, state="06") + row(0, port=9, state="06"), "tcp", 4), [])
        with self.assertRaises(Unverified):
            parse_table(HEADER + row(0, state="0A"), "tcp", 4)

    def test_only_ipv6_may_be_absent(self):
        for absent, ok in ({"udp6", "tcp6"}, True), ({"udp"}, False), ({"tcp"}, False), ({"udp", "tcp", "udp6", "tcp6"}, False):
            with self.subTest(absent=sorted(absent)), tempfile.TemporaryDirectory() as d:
                for name in {"udp", "tcp", "udp6", "tcp6"} - absent:
                    with open(os.path.join(d, name), "w") as f:
                        f.write(HEADER)
                real, exists = open, os.path.exists
                with patch.object(checks, "open", lambda p, *a: real(p.replace("/proc/7/net", d), *a), create=True), \
                        patch.object(checks.os.path, "exists", lambda p: exists(p.replace("/proc/7/net", d))):
                    if ok:
                        self.assertEqual(checks.sockets(7), [[], []])
                    else:
                        with self.assertRaises(Unverified):
                            checks.sockets(7)


class Judgement(unittest.TestCase):
    def test_bind(self):
        cases = {
            "healthy": ([udp(1)], True),
            "missing": ([], False),
            "wrong address": ([udp(1, "0200007F")], False),
            "wrong port": ([udp(1, port=2056)], False),
            "IPv4 wildcard": ([udp(1, "00000000")], False),
            "IPv6 wildcard": ([udp(1, "0" * 32, family=6)], False),
            "IPv6 instead": ([udp(1, LOOPBACK6, family=6)], False),
            "twice on one address and port": ([udp(1), udp(2)], False),
            "extra": ([udp(1), udp(2, port=40000)], False),
            "extra IPv6": ([udp(1), udp(2, LOOPBACK6, 40000, 6)], False),
            "extra wildcard": ([udp(1), udp(2, "00000000")], False),
            "opened by another user": ([udp(1, uid="1000")], False),
            "held by several processes": ([udp(1, holders=2)], False),
        }
        for name, (found, ok) in cases.items():
            with self.subTest(name):
                self.assertEqual(not bind_problems(found, LOOPBACK, ["65532"]), ok)

    def test_messages_hold_counts_only(self):
        text = "; ".join(bind_problems([udp(77), udp(78), udp(79, "0200007F", 40123)], LOOPBACK, ["0"]))
        self.assertIn("1 UDP/IPv4", text)
        for private in ("7F", "127.", "40123", "77", "78", "79", "65532"):
            self.assertNotIn(private, text)


class Container:
    """A container that exists only as generated evidence."""
    kind = "compose"
    settings = {}

    def __init__(self, mode="host"):
        self.info = {"Id": "c", "HostConfig": {"NetworkMode": mode}, "State": {"Pid": 7, "StartedAt": "1"}}
        self.starts = 0

    def inspect(self):
        return self.info

    def pid(self):
        return 7

    def running(self):
        return True


def status(uids):
    return "Name:\tx\nUid:\t" + "\t".join(uids) + "\n"


def judge(new, before=(), mode="host", start_times=("5", "5"), users=(("65532",) * 4,) * 2):
    """(UDP problems, TCP problems) of a container with these sockets in the host's namespace."""
    lab = Lab(Container(mode), 2, say=lambda _: None)
    split = [[[s for s in items if s.proto == p] for p in ("udp", "tcp")] for items in (before, [*before, *new])]
    lab.base = split[0]
    with patch.object(checks, "sockets", return_value=split[1]), patch.object(checks, "started", side_effect=start_times), \
            patch.object(checks, "open", side_effect=[io.StringIO(status(u)) for u in users], create=True):
        return lab.socket_problems()


class ContainerSockets(unittest.TestCase):
    """What the lab cannot attribute it must not excuse."""
    def test_healthy(self):
        self.assertEqual(judge([udp(1)]), ([], []))

    def test_sockets_from_before_the_start_do_not_count(self):
        self.assertEqual(judge([udp(1)], [udp(8, port=53), tcp(9)]), ([], []))

    def test_every_new_socket_counts_whoever_opened_it(self):
        """Unrelated, a child's, handed over, or mixed: they look the same from here, so all are refused."""
        for name, extra in (("udp", [udp(2, port=40000)]), ("udp, other user", [udp(2, port=40000, uid="1000")]),
                            ("udp IPv6", [udp(2, LOOPBACK6, 40000, 6)]), ("mixed", [udp(2, port=40000), tcp(3)])):
            with self.subTest(name):
                self.assertTrue(judge([udp(1), *extra])[0])
        for name, extra in ("tcp", tcp(2)), ("tcp IPv6", tcp(2, LOOPBACK6, 6)):
            with self.subTest(name):
                self.assertEqual(judge([udp(1), extra])[0], [])
                self.assertTrue(judge([udp(1), extra])[1])

    def test_a_second_socket_where_one_was_before_counts(self):
        """Comparing addresses and ports alone missed this one."""
        self.assertTrue(judge([udp(1), udp(2, port=53)], [udp(8, port=53)])[0])
        self.assertTrue(judge([udp(1), tcp(2)], [tcp(9)])[1])

    def test_foreign_socket_on_2055(self):
        self.assertTrue(judge([udp(1, uid="1000")])[0])
        self.assertTrue(judge([udp(1), udp(2, uid="1000")])[0])

    def test_changed_or_unknown_target_is_unverified(self):
        for name, kw in ("restarted meanwhile", {"start_times": ("5", "6")}), ("other network", {"mode": "bridge"}), \
                ("gone", {"start_times": FileNotFoundError()}), ("other user meanwhile", {"users": (("65532",) * 4, ("0",) * 4)}), \
                ("user unreadable", {"users": ((), ())}):
            with self.subTest(name):
                for problems in judge([udp(1)], **kw):
                    self.assertRegex(problems[0], "^unverified: ")

    def test_unreadable_evidence_is_not_an_empty_list(self):
        lab = Lab(Container(), 2, say=lambda _: None)
        lab.base = [[], []]
        with patch.object(lab, "identity", return_value=("c", 7, "1", "5", ("65532",) * 4)), patch.object(checks, "sockets", side_effect=Unverified("cut off")) as look:
            self.assertEqual(lab.socket_problems(), (["unverified: cut off"],) * 2)
            self.assertEqual(look.call_count, 1)
            self.assertEqual(lab.await_socket(), "unverified: cut off")
            self.assertEqual(look.call_count, 2, "bad evidence must not be tried again")


class Guard(unittest.TestCase):
    """UDP 2055 must be free before every start, on any address."""
    def lab(self, tables):
        target = Mock(kind="compose")
        target.stop.return_value = (0, 0.1)
        target.logs.return_value = (b"", b"")
        target.cleanup.return_value = []
        lab = Lab(target, 2, ("stop",), say=lambda _: None)
        for p in (patch.object(checks, "sockets", side_effect=tables), patch.object(lab, "port_free", return_value=True)):
            p.start()
            self.addCleanup(p.stop)
        return lab, target

    def test_first_start(self):
        for name, taken in ("same address", udp(1)), ("other address", udp(1, "0200007F")), ("IPv6", udp(1, LOOPBACK6, family=6)):
            with self.subTest(name):
                lab, target = self.lab([[[taken], []]])
                with self.assertRaises(TargetError):
                    lab.run()
                target.prepare.assert_not_called()
                target.start.assert_not_called()

    def test_restart(self):
        lab, target = self.lab([[[udp(1, "0200007F")], []]])
        with patch.object(lab, "wait_row", side_effect=checks.ContractError("not needed")):
            lab.stop()
        target.start.assert_not_called()
        self.assertEqual([r["status"] for r in lab.results if r["check"] == "stop: UDP socket is released"], ["FAIL"])


# Runs the stand-in with one planted fault. Helpers hold a pipe and end with it.
PLANT = """
import os, runpy, socket, subprocess, sys
stub, fault, path = sys.argv[1:]
host = os.environ["FLOWWATCH_BIND"]
CHILD = '''
import os, socket, sys
s = socket.socket(socket.AF_INET, getattr(socket, sys.argv[1]))
s.bind((sys.argv[2], 0))
if sys.argv[1] == "SOCK_STREAM":
    s.listen()
print("open", flush=True)
sys.stdin.read()
'''
def child(kind):
    global keep
    keep = subprocess.Popen([sys.executable, "-c", CHILD, kind, host], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    keep.stdout.readline()
if fault == "child-udp":
    child("SOCK_DGRAM")
if fault in ("child-tcp", "mixed"):
    child("SOCK_STREAM")
if fault == "mixed":
    more = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    more.bind((host, 0))
if fault == "restart-only":
    if os.path.exists(path):
        child("SOCK_STREAM")
    open(path, "w").close()
if fault == "handed-over":
    with socket.socket(socket.AF_UNIX) as s:
        s.connect(path)
        _, fds, _, _ = socket.recv_fds(s, 1, 1)
bind = socket.socket.bind
def planted(self, address):
    global twin
    if address[1] == 2055 and fault == "twin":
        self.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
        bind(self, address)
        twin = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        twin.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
        return bind(twin, address)
    bind(self, address)
    if address[1] == 2055 and fault == "shared":
        r, w = os.pipe()
        if os.fork() == 0:
            os.close(w)
            os.read(r, 1)
            os._exit(0)
        os.close(r)
socket.socket.bind = planted
sys.argv = [stub]
runpy.run_path(stub, run_name="__main__")
"""
AGAIN = {"restart: no TCP listener"}
PLANTS = {  # fault: (section, exactly these socket checks fail)
    "": ("runtime", set()),
    "unrelated": ("runtime", set()),
    "child-udp": ("runtime", {BIND}),
    "child-tcp": ("runtime", {LISTENER}),
    "mixed": ("runtime", {BIND, LISTENER}),
    "twin": ("runtime", {BIND}),
    "shared": ("runtime", {BIND}),
    "handed-over": ("runtime", {LISTENER}),
    "restart-only": ("stop", AGAIN),
    "clean restart": ("stop", set()),
}


def run_plant(net, fault, section):
    bind, exporter, _ = addresses(net)
    settings = {"FLOWWATCH_BIND": bind, "FLOWWATCH_EXPORTER": exporter, "FLOWWATCH_INTERVAL": "2s"}
    with tempfile.TemporaryDirectory(prefix="flowlab-") as d, socket.socket() as listener, \
            socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as other, socket.socket(socket.AF_UNIX) as door:
        path = os.path.join(d, "x")
        if fault in ("unrelated", "handed-over"):
            for s in (listener, other):
                s.bind((bind, 0))
            listener.listen()
        if fault == "handed-over":  # this process opens the listener and keeps running
            door.bind(path)
            door.listen()

            def give():
                with door.accept()[0] as c:
                    socket.send_fds(c, [b"x"], [listener.fileno()])
            threading.Thread(target=give, daemon=True).start()
        target = ProcessTarget([sys.executable, "-c", PLANT, STUB, fault, path], settings)
        return {r["check"]: r["detail"] for r in Lab(target, 2, (section,), say=lambda _: None, net=net).run()
                if r["status"] == "FAIL"}


class LocalProcess(unittest.TestCase):
    def test_real_sockets(self):
        """Every socket that the process or a child holds counts, and no other."""
        with ThreadPoolExecutor(len(PLANTS)) as pool:
            runs = {f: pool.submit(run_plant, net, f, section) for net, (f, (section, _)) in enumerate(PLANTS.items(), 41)}
        socket_checks = {BIND, LISTENER, "restart: binds only the configured address on UDP 2055"} | AGAIN
        for fault, done in runs.items():
            with self.subTest(fault=fault or "none"):
                failed = done.result()
                want = PLANTS[fault][1]
                self.assertEqual(set(failed) & socket_checks, want, failed)
                if fault in ("", "unrelated", "clean restart"):
                    self.assertEqual(failed, {})
                self.assertNotIn("unverified", str([failed[c] for c in want]))


if __name__ == "__main__":
    unittest.main()
