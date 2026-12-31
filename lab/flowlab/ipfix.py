"""Minimal IPFIX v10 (RFC 7011) *encoder*. Deliberately shares no code with any decoder."""
import ipaddress
import struct

ENTERPRISE_BIT = 0x8000
VARLEN = 0xFFFF
REVERSE_PEN = 29305  # RFC 5103 reverse information elements

# Standard information elements, (id, length)
OCTETS = (1, 8)
OCTETS_32 = (1, 4)  # reduced-size encoding, RFC 7011 section 6.2
PACKETS = (2, 8)
PROTOCOL = (4, 1)
SRC4, DST4 = (8, 4), (12, 4)
IF_IN, IF_OUT = (10, 4), (14, 4)
POST_OCTETS = (23, 8)
SRC6, DST6 = (27, 16), (28, 16)
SAMPLING_INTERVAL = (34, 4)
VLAN = (58, 2)
OCTETS_TOTAL = (85, 8)
APP_NAME = (96, VARLEN)
DOT1Q_VLAN = (243, 2)
SELECTOR_ID = (302, 8)
SELECTOR_ALGORITHM = (304, 2)
SAMPLING_PKT_INTERVAL, SAMPLING_PKT_SPACE = (305, 4), (306, 4)
EXPORTED_MESSAGES = (41, 8)
OBSERVATION_DOMAIN = (149, 4)
REVERSE_OCTETS = (1, 8, REVERSE_PEN)


def ip(text):
    return ipaddress.ip_address(text).packed


def _specs(fields):
    out = b""
    for f in fields:
        if len(f) == 3:
            out += struct.pack("!HHI", f[0] | ENTERPRISE_BIT, f[1], f[2])
        else:
            out += struct.pack("!HH", *f)
    return out


def template(tid, fields):
    """One template record."""
    return struct.pack("!HH", tid, len(fields)) + _specs(fields)


def options_template(tid, scope, fields):
    """One options template record; scope fields come first."""
    head = struct.pack("!HHH", tid, len(scope) + len(fields), len(scope))
    return head + _specs(list(scope) + list(fields))


def record(fields, values, long_varlen=False):
    if len(fields) != len(values):
        raise ValueError("field/value count mismatch")
    out = b""
    for f, value in zip(fields, values):
        if f[1] == VARLEN:
            if long_varlen or len(value) >= 255:
                out += b"\xff" + struct.pack("!H", len(value)) + value
            else:
                out += bytes([len(value)]) + value
        else:
            raw = value if isinstance(value, bytes) else value.to_bytes(f[1], "big")
            if len(raw) != f[1]:
                raise ValueError("value does not fit field")
            out += raw
    return out


def set_(set_id, *records, padding=0, length=None):
    body = b"".join(records) + b"\0" * padding
    return struct.pack("!HH", set_id, len(body) + 4 if length is None else length) + body


def template_set(*records, **kw):
    return set_(2, *records, **kw)


def options_template_set(*records, **kw):
    return set_(3, *records, **kw)


def message(domain, *sets, seq=0, version=10, length=None, export_time=1796126400):
    body = b"".join(sets)
    size = 16 + len(body) if length is None else length
    return struct.pack("!HHIII", version, size, export_time, seq, domain) + body
