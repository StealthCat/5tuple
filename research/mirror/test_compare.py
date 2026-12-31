"""python3 -m unittest discover -s research/mirror"""
import copy
import ipaddress
import json
import pathlib
import random
import unittest

import compare as c

HERE = pathlib.Path(__file__).parent
FLOW = ("192.0.2.1", "192.0.2.2", 1000, 2000, 6)


def one(rows, **kw):
    results = c.reconcile(rows, **kw)
    assert len(results) == 1, results
    return results[0][1:3]


class Reconcile(unittest.TestCase):
    def gateway(self, octets=1000, start=0, end=10, number=1):
        return c.row(c.GATEWAY, number, FLOW, start, end, octets)

    def sensor(self, octets=1000, start=0, end=10, vlan=10, number=1):
        return c.row(c.SENSOR, number, FLOW, start, end, octets, vlan)

    def test_two_points_count_once(self):
        self.assertEqual(one([self.gateway(), self.sensor(1010)]), (1000, "corroborated"))
        self.assertEqual(one([self.gateway(), self.sensor(1500)]), (1000, "conflicting"))
        self.assertEqual(one([self.sensor()]), (1000, "single source"))

    def test_parts_and_replays(self):
        parts = [self.gateway(400, 0, 5, 1), self.gateway(600, 5, 10, 2), self.sensor()]
        self.assertEqual(one(parts + [copy.deepcopy(parts[1])]), (1000, "corroborated"))

    def test_routed_copies_at_one_point(self):
        self.assertEqual(one([self.sensor(vlan=10), self.sensor(vlan=20, number=2)]), (1000, "single source"))
        self.assertEqual(one([self.sensor(vlan=10), self.sensor(500, vlan=20, number=2)]), (1000, "conflicting"))

    def test_loss_never_counts_as_agreement_or_conflict(self):
        lossy = {"lossy": {c.SENSOR}}
        self.assertEqual(one([self.gateway(), self.sensor()], **lossy), (1000, "single source"))
        self.assertEqual(one([self.gateway(), self.sensor(700)], **lossy), (1000, "single source"))
        self.assertEqual(one([self.sensor(700)], **lossy), (700, "at least"))

    def test_port_reuse_is_another_flow(self):
        rows = [self.gateway(1), self.gateway(2, 100, 110, 2)]
        self.assertEqual([r[1] for r in c.reconcile(rows)], [1, 2])

    def test_unusable_rows_are_reported_not_counted(self):
        for field, value in (("bytes_delta", None), ("start_utc", "unknown"), ("src_port", None),
                             ("sampling", {"source": "record", "legacy_interval": 100})):
            r = self.gateway()
            r["flow"].pop(field, None)
            if value:
                r["flow"][field] = value
            self.assertEqual(one([r]), (None, "unusable"), field)

    def test_known_limits(self):
        # Reused private addresses in two VLANs look like one routed flow.
        self.assertEqual(one([self.sensor(vlan=10), self.sensor(vlan=20, number=2)])[0], 1000)
        # Merged copies from a mirror of both directions cannot be noticed.
        self.assertEqual(one([self.sensor(2000)]), (2000, "single source"))


class Comparison(unittest.TestCase):
    def test_results_file_is_current(self):
        self.assertEqual((HERE / "RESULTS.md").read_text(encoding="utf-8"), c.report())

    def test_order_does_not_matter(self):
        for links, arriving in c.DESIGNS.values():
            rows = c.observe(links, arriving)
            want = sorted(map(repr, ((k, o, l) for k, o, l, _ in c.reconcile(rows))))
            random.Random(49).shuffle(rows)
            self.assertEqual(want, sorted(map(repr, ((k, o, l) for k, o, l, _ in c.reconcile(rows)))))

    def test_claims_made_in_the_paper(self):
        real = c.truth()
        seen = {name: {k for k, *_ in c.summary(name)[1]} for name in c.DESIGNS}
        self.assertEqual(seen["Gateway export only"], seen["+ gateway uplink"])
        self.assertLess(seen["Gateway export only"], seen["+ access ports, inbound copies"])
        self.assertTrue(seen["+ internet side of NAT"] - set(real))
        for case in c.CASES["Same VLAN, same access point"]:
            self.assertFalse(any((4, *case[:5]) in s for s in seen.values()))
        # No flow is overcounted where each packet is copied once.
        for name in ("+ gateway uplink", "+ access ports, inbound copies", "+ inbound copies, 20% lost"):
            for key, octets, *_ in c.summary(name)[1]:
                self.assertLessEqual(octets, real[key])

    def test_loss_model(self):
        self.assertEqual(c.mirror_loss([1000] * 1000), 0)
        self.assertAlmostEqual(c.mirror_loss([2000] * 1000, buffer_mb=0), 0.5)
        self.assertEqual(c.mirror_loss([0] * 9 + [1]), 0)

    def test_only_documentation_addresses(self):
        nets = [ipaddress.ip_network(n) for n in ("192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24")]
        for links, arriving in c.DESIGNS.values():
            for r in c.observe(links, arriving):
                json.dumps(r)
                for key in ("src_addr", "dst_addr"):
                    self.assertTrue(any(ipaddress.ip_address(r["flow"][key]) in n for n in nets))


if __name__ == "__main__":
    unittest.main()
