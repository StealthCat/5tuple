"""Does the harness itself work? Includes proof that it catches broken collectors."""
import json
import os
import struct
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch
from concurrent.futures import ThreadPoolExecutor

from flowlab import contract, ipfix as x, scenarios as sc
from flowlab.checks import SECTIONS, Lab, Sock, addresses
from flowlab.targets import ProcessTarget
from stub import collector

STUB = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "stub", "collector.py")
CASES = os.path.join(os.path.dirname(STUB), "..", "..", "contracts", "summary-v1", "cases.json")
EXAMPLE = ('{"schema":1,"end_utc":"2026-12-01T12:01:00Z","seconds":60,"datagrams":22,"rejected":1,'
           '"invalid":1,"missing_template":2,"templates":3,"options":1,"records":104,"ipv4":81,"ipv6":22,'
           '"vlan":0,"interfaces":90,"sampling":1,"octets":532400}')


class Encoder(unittest.TestCase):
    def test_template_message_bytes(self):
        got = x.message(7, x.template_set(x.template(256, [x.SRC4, x.OCTETS])), seq=5, export_time=1)
        self.assertEqual(got.hex(), "000a" "0020" "00000001" "00000005" "00000007"
                                    "0002" "0010" "0100" "0002" "0008" "0004" "0001" "0008")

    def test_options_template_and_enterprise_bytes(self):
        self.assertEqual(x.options_template(400, [x.SELECTOR_ID], [x.SAMPLING_PKT_INTERVAL]).hex(),
                         "0190" "0002" "0001" "012e" "0008" "0131" "0004")
        self.assertEqual(x.template(256, [x.REVERSE_OCTETS]).hex(), "0100" "0001" "8001" "0008" "00007279")

    def test_variable_length_forms(self):
        self.assertEqual(x.record([x.APP_NAME], [b"ab"]).hex(), "026162")
        self.assertEqual(x.record([x.APP_NAME], [b"ab"], long_varlen=True).hex(), "ff00026162")

    def test_scenarios_count_their_own_datagrams(self):
        for s in sc.DECODE:
            self.assertEqual(len(s.sends), s.expected["datagrams"], s.name)
            self.assertEqual(sum(w == sc.WRONG for w, _ in s.sends), s.expected.get("rejected", 0), s.name)

    def test_only_malformed_messages_have_bad_lengths(self):
        for s in sc.DECODE:
            for who, m in s.sends:
                if s.name != "malformed" and who == sc.OK:
                    self.assertEqual(struct.unpack_from("!HH", m), (10, len(m)), s.name)


class Contract(unittest.TestCase):
    def test_documented_example(self):
        self.assertEqual(contract.parse_row(EXAMPLE)["records"], 104)

    def test_fractional_seconds(self):
        contract.parse_row(EXAMPLE.replace('"seconds":60', '"seconds":2.5').replace("00Z", "00.123456789Z"))

    def test_rejects(self):
        for old, new in (('"schema":1', '"schema":2'), ('"schema":1', '"schema":true'),
                         ('"octets":532400', '"octets":1.5'), ('"octets":532400', '"octets":-1'),
                         ('"octets":532400', '"octets":1,"octets":2'), ('"vlan":0,', ""),
                         ('"vlan":0', '"vlan":105'), ('"seconds":60', '"seconds":NaN'),
                         ('"vlan":0', '"vlan":0,"exporter":"x"'), ("12:01:00Z", "12:01:00+01:00"),
                         ("12-01T", "13-01T"), (",", ", "), ("}", "")):
            with self.subTest(new=new), self.assertRaises(contract.ContractError):
                contract.parse_row(EXAMPLE.replace(old, new))
        for line in ("", "[]", "null", "listening"):
            with self.subTest(line=line), self.assertRaises(contract.ContractError):
                contract.parse_row(line)


class SharedCases(unittest.TestCase):
    def test_agrees_with_contract_cases(self):
        """Same verdicts as contracts/summary-v1, except the lab's stricter producer rules."""
        with open(CASES) as f:
            cases = json.load(f)
        cases = cases["cases"] if isinstance(cases, dict) else cases
        self.assertTrue(cases)
        for case in cases:
            with self.subTest(case=case.get("name", case["line"][:60])):
                try:
                    contract.parse_row(case["line"])
                    error = None
                except contract.ContractError as e:
                    error = str(e)
                if case["valid"]:
                    self.assertTrue(error is None or "undocumented keys" in error and "missing keys []" in error
                                    or error == "row is not compact", error)
                else:
                    self.assertIsNotNone(error, case.get("reason"))


# Each fault runs one section and must trip these checks.
FAULTS = {
    "default-settings": ("startup", ["startup: refuses missing FLOWWATCH_BIND"]),
    "any-source": ("decode", ["decode: wrong-source"]),
    "octet-total": ("decode", ["decode: octet-semantics"]),
    "cumulative": ("windows", ["windows: each row is independent, not cumulative"]),
    "skip-idle": ("windows", ["windows: idle window is all zero"]),
    "web": ("runtime", ["runtime: no web or other TCP listener"]),
    "extra-udp": ("runtime", ["runtime: binds only the configured address on UDP 2055"]),
    "log-flood": ("runtime", ["runtime: bad traffic does not flood stderr", "output: no addresses in normal logs"]),
    "abrupt-stop": ("stop", ["stop: final partial row is flushed"]),
}


def run_stub(net, fault, section):
    bind, exporter, _ = addresses(net)
    settings = {"FLOWWATCH_BIND": bind, "FLOWWATCH_EXPORTER": exporter, "FLOWWATCH_INTERVAL": "2s"}
    target = ProcessTarget([sys.executable, STUB], settings, {"LAB_STUB_FAULT": fault})
    results = Lab(target, 2, (section,), say=lambda _: None, net=net).run()
    return [r for r in results if r["status"] == "FAIL"]


class EndToEnd(unittest.TestCase):
    def test_stand_ins(self):
        """A healthy stand-in passes every section; each broken one is caught."""
        jobs = [("", s) for s in SECTIONS] + [(f, s) for f, (s, _) in FAULTS.items()]
        # Mostly waiting for windows to close, so more jobs than cores is fine.
        with ThreadPoolExecutor(8) as pool:
            runs = [pool.submit(run_stub, net, *job) for net, job in enumerate(jobs, 1)]
        for (fault, section), done in zip(jobs, runs):
            with self.subTest(fault=fault or "none", section=section):
                failed = done.result()
                if fault:
                    self.assertLessEqual(set(FAULTS[fault][1]), {r["check"] for r in failed})
                else:
                    self.assertEqual(failed, [], json.dumps(failed, indent=1))


class BindSafety(unittest.TestCase):
    def test_legacy_fault_cannot_widen_the_bind(self):
        settings = dict(FLOWWATCH_BIND="127.0.1.1", FLOWWATCH_EXPORTER="127.0.1.2",
                        FLOWWATCH_INTERVAL="2s", LAB_STUB_FAULT="wildcard-bind")
        with patch.dict(os.environ, settings), patch.object(collector, "FAULT", "wildcard-bind"), \
                patch.object(collector.socket, "socket") as socket:
            socket.return_value.bind.side_effect = InterruptedError
            with self.assertRaises(InterruptedError):
                collector.main()
            socket.return_value.bind.assert_called_once_with(("127.0.1.1", 2055))

    def test_stub_rejects_non_loopback_before_opening_sockets(self):
        settings = dict(FLOWWATCH_EXPORTER="127.0.0.2", FLOWWATCH_INTERVAL="2s")
        for bind in ("0.0.0.0", "192.0.2.1", "255.255.255.255"):
            with self.subTest(bind=bind), patch.dict(os.environ, settings, FLOWWATCH_BIND=bind), \
                    patch.object(collector.socket, "socket") as socket:
                with self.assertRaisesRegex(SystemExit, "invalid settings"):
                    collector.main()
                socket.assert_not_called()

    def test_wildcard_bind_is_caught_without_opening_one(self):
        # Feed the runtime check synthetic socket observations, never a host-wide listener.
        target = Mock(kind="process")
        target.logs.return_value = (b"", b"")
        for address, expected in (("0100007F", "PASS"), ("00000000", "FAIL"), ("0" * 32, "FAIL")):
            found = Sock("udp", 4 if len(address) == 8 else 6, address, 2055, "0", "1", 1)
            with self.subTest(address=address):
                lab = Lab(target, 2, say=lambda _: None)
                with patch.object(lab, "target_sockets", return_value=([found], [], None)), \
                        patch.object(lab, "exchange"):
                    lab.runtime()
                self.assertEqual([r["status"] for r in lab.results
                                  if r["check"] == "runtime: binds only the configured address on UDP 2055"],
                                 [expected])


# Runs the stand-in, but its web listener reports to a directory when it is
# about to open and then waits there for permission.
HELD_LISTENER = """
import http.server, os, runpy, sys, time
stub, gate = sys.argv[1:]
class Held(http.server.HTTPServer):
    def __init__(self, *args):
        open(os.path.join(gate, "waiting"), "w").close()
        while not os.path.exists(os.path.join(gate, "open")):
            time.sleep(0.01)
        super().__init__(*args)
http.server.HTTPServer = Held
runpy.run_path(stub, run_name="__main__")
"""
LISTENER_CHECK = FAULTS["web"][1][0]


class HeldLab(Lab):
    """Lets the listener open only after the harness has reacted to its absence.

    Either the harness polled and rightly found the stand-in not ready, or it
    went ahead and judged the listeners. The order of events decides, not timing.
    """
    gate = held = None

    def allow(self):
        open(os.path.join(self.gate, "open"), "w").close()

    def target_sockets(self):
        waiting = os.path.exists(os.path.join(self.gate, "waiting"))
        found = super().target_sockets()
        if waiting and not found[0]:
            self.held = True
            self.allow()
        return found

    def check(self, name, *args, **kw):
        if name == LISTENER_CHECK:
            self.allow()
        return super().check(name, *args, **kw)


class DelayedStartup(unittest.TestCase):
    def run_held(self, net, fault):
        bind, exporter, _ = addresses(net)
        settings = {"FLOWWATCH_BIND": bind, "FLOWWATCH_EXPORTER": exporter, "FLOWWATCH_INTERVAL": "2s"}
        with tempfile.TemporaryDirectory(prefix="flowlab-") as gate:
            target = ProcessTarget([sys.executable, "-c", HELD_LISTENER, STUB, gate], settings, {"LAB_STUB_FAULT": fault})
            lab = HeldLab(target, 2, ("runtime",), say=lambda _: None, net=net)
            lab.gate = gate
            return lab, [r["check"] for r in lab.run() if r["status"] == "FAIL"]

    def test_slow_listener_is_still_caught(self):
        lab, failed = self.run_held(1, "web")
        self.assertEqual(failed, [LISTENER_CHECK])
        self.assertTrue(lab.held, "the listener was never held back")

    def test_healthy_stand_in_still_passes(self):
        _, failed = self.run_held(2, "")
        self.assertEqual(failed, [])


if __name__ == "__main__":
    unittest.main()
