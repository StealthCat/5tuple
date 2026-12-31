"""Synthetic traffic with hand-written expected counts.

Expectations are literals on purpose: deriving them from the encoder would hide
mistakes. Each scenario uses its own observation domain, so template state never
leaks between scenarios. Counters not listed are expected to be zero.
Addresses are documentation ranges (RFC 5737, RFC 3849).
"""
from collections import namedtuple

from .ipfix import (APP_NAME, DOT1Q_VLAN, DST4, DST6, EXPORTED_MESSAGES, IF_IN, IF_OUT,
                    OBSERVATION_DOMAIN, OCTETS, OCTETS_32, OCTETS_TOTAL, POST_OCTETS, PROTOCOL,
                    REVERSE_OCTETS, SAMPLING_INTERVAL, SAMPLING_PKT_INTERVAL, SAMPLING_PKT_SPACE,
                    SELECTOR_ALGORITHM, SELECTOR_ID, SRC4, SRC6, VLAN, ip, message,
                    options_template, options_template_set, record, set_, template, template_set)

OK, WRONG = "exporter", "stranger"
CANARY = b"FLOWLAB-CANARY-PAYLOAD"
Scenario = namedtuple("Scenario", "name sends expected")

V4 = [SRC4, DST4, OCTETS]
A, B = ip("192.0.2.10"), ip("198.51.100.20")
A6, B6 = ip("2001:db8::10"), ip("2001:db8::20")
Z4, Z6 = bytes(4), bytes(16)


def v4_template(tid=256):
    return template_set(template(tid, V4))


def v4_data(*octets, tid=256):
    return set_(tid, *[record(V4, [A, B, n]) for n in octets])


def _families():
    v6 = [SRC6, DST6, OCTETS]
    both = [SRC4, DST4, SRC6, DST6, OCTETS]
    d = 100
    return Scenario("ipv4-ipv6", [
        (OK, message(d, template_set(template(256, V4), template(257, v6), template(258, both)))),
        (OK, message(d, v4_data(100, 200))),
        (OK, message(d, set_(257, record(v6, [A6, B6, 1000])))),
        # Dual-stack template: one v4-only, one v6-only, one all-zero record.
        (OK, message(d, set_(258, record(both, [A, Z4, Z6, Z6, 1]), record(both, [Z4, Z4, Z6, B6, 2]),
                             record(both, [Z4, Z4, Z6, Z6, 4])))),
    ], dict(datagrams=4, templates=3, records=6, ipv4=3, ipv6=2, octets=1307))


def _vlan_interfaces():
    f = [SRC4, VLAN, IF_IN, IF_OUT, OCTETS]
    q = [SRC4, DOT1Q_VLAN, OCTETS]
    d = 110
    return Scenario("vlan-interfaces", [
        (OK, message(d, template_set(template(300, f), template(301, q)))),
        (OK, message(d, set_(300, record(f, [A, 42, 1, 2, 10]), record(f, [A, 0, 0, 3, 10]),
                             record(f, [A, 0, 4, 0, 10]), record(f, [A, 0, 0, 0, 10])),
                     set_(301, record(q, [A, 43, 5]), record(q, [A, 0, 5])))),
    ], dict(datagrams=2, templates=2, records=6, ipv4=6, vlan=2, interfaces=3, octets=50))


def _octets():
    f = [SRC4, OCTETS_TOTAL, POST_OCTETS, REVERSE_OCTETS, OCTETS_32]
    bare = [SRC4, PROTOCOL]
    d = 120
    return Scenario("octet-semantics", [
        (OK, message(d, template_set(template(256, f), template(257, bare), template(258, V4)))),
        # Only the reduced-size forward delta (7) counts, not total, post or reverse octets.
        (OK, message(d, set_(256, record(f, [A, 10**6, 10**7, 10**8, 7])))),
        (OK, message(d, set_(257, record(bare, [A, 6])))),
        (OK, message(d, v4_data(2**40, tid=258))),
    ], dict(datagrams=4, templates=3, records=3, ipv4=3, octets=2**40 + 7))


def _sampling():
    opt = [SELECTOR_ALGORITHM, SAMPLING_PKT_INTERVAL, SAMPLING_PKT_SPACE]
    flow = [SRC4, SAMPLING_INTERVAL, OCTETS]
    d = 130
    return Scenario("sampling-options", [
        (OK, message(d, options_template_set(options_template(400, [SELECTOR_ID], opt),
                                             options_template(401, [OBSERVATION_DOMAIN], [EXPORTED_MESSAGES])),
                     template_set(template(402, flow), template(256, V4)))),
        (OK, message(d, set_(400, record([SELECTOR_ID] + opt, [1, 1, 1, 99])))),
        (OK, message(d, set_(401, record([OBSERVATION_DOMAIN, EXPORTED_MESSAGES], [d, 5])))),
        # Octets must not be multiplied by the 1-in-100 rate.
        (OK, message(d, set_(402, record(flow, [A, 100, 11])), v4_data(12))),
    ], dict(datagrams=4, templates=4, options=2, records=2, ipv4=2, sampling=2, octets=23))


def _missing():
    d = 140
    return Scenario("missing-template", [
        (OK, message(d, v4_data(1))),
        (OK, message(d, v4_data(1), v4_data(1, tid=257))),  # two unknown sets, one message
        (OK, message(d, v4_template())),
        (OK, message(d, v4_data(1, tid=999), v4_data(8, 9))),  # known set still counts
        (OK, message(d + 1, v4_data(1))),  # templates are scoped to an observation domain
    ], dict(datagrams=5, missing_template=4, templates=1, records=2, ipv4=2, octets=17))


def _refresh():
    changed = [IF_IN, OCTETS, SRC6]
    d = 150
    return Scenario("template-refresh", [
        (OK, message(d, v4_template())),
        (OK, message(d, v4_data(1))),
        (OK, message(d, v4_template())),
        (OK, message(d, v4_data(2))),
        (OK, message(d, template_set(template(256, changed)))),
        (OK, message(d, set_(256, record(changed, [7, 4, A6])))),
    ], dict(datagrams=6, templates=3, records=3, ipv4=2, ipv6=1, interfaces=1, octets=7))


def _varlen_padding():
    f = [SRC4, APP_NAME, OCTETS]
    d = 160
    return Scenario("variable-length-and-padding", [
        (OK, message(d, template_set(template(256, f)))),
        (OK, message(d, set_(256, record(f, [A, CANARY, 1]), record(f, [A, CANARY, 2], long_varlen=True),
                             record(f, [A, b"", 4])))),
        (OK, message(d, template_set(template(257, V4)))),
        (OK, message(d, set_(257, record(V4, [A, B, 8]), padding=3))),
    ], dict(datagrams=4, templates=2, records=4, ipv4=4, octets=15))


def malformed_messages(d=170):
    good = v4_template()
    return [
        b"",                                                # empty datagram
        message(d)[:10],                                    # truncated header
        message(d, good, version=9),                        # NetFlow v9 is unsupported
        message(d, good, length=500),                       # longer than the datagram
        message(d, good, length=8),                         # shorter than its own header
        message(d, set_(2, template(256, V4), length=400)),  # set runs past the message
        message(d, set_(2, template(256, V4), length=2)),   # set shorter than its header
        message(d, template_set(template(256, V4)[:-4])),   # template lacks a field spec
    ]


def _malformed():
    sends = [(OK, m) for m in malformed_messages()]
    # Still decodes afterwards, in the same domain.
    sends += [(OK, message(170, v4_template())), (OK, message(170, v4_data(6)))]
    return Scenario("malformed", sends,
                    dict(datagrams=10, invalid=8, templates=1, records=1, ipv4=1, octets=6))


def _wrong_source():
    d = 180
    return Scenario("wrong-source", [
        (WRONG, message(d, v4_template())),
        (WRONG, message(d, v4_data(500))),
        (WRONG, b"\x00\x01garbage"),             # rejected before decoding, so not invalid
        (OK, message(d, v4_data(500))),          # stranger's template must not be usable
        (OK, message(d, v4_template(), v4_data(3))),
        (WRONG, message(d, v4_data(500))),
    ], dict(datagrams=6, rejected=4, missing_template=1, templates=1, records=1, ipv4=1, octets=3))


DECODE = [_families(), _vlan_interfaces(), _octets(), _sampling(), _missing(), _refresh(),
          _varlen_padding(), _malformed(), _wrong_source()]

LOGGED_BYTES = [CANARY]
LOGGED_ADDRESSES = ["192.0.2.10", "198.51.100.20", "2001:db8:", "2001:0db8:"]
