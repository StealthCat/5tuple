"""STAND-IN collector, for testing the lab harness only. It is not FlowWatch's collector.

Independent of flowlab: it has its own decoder. LAB_STUB_FAULT deliberately
breaks one behaviour so the self-tests can prove the harness notices.
"""
import datetime
import http.server
import ipaddress
import json
import os
import re
import select
import signal
import socket
import struct
import sys
import time

FAULT = os.environ.get("LAB_STUB_FAULT", "")
COUNTERS = ("datagrams rejected invalid missing_template templates options records "
            "ipv4 ipv6 vlan interfaces sampling octets").split()
SAMPLING = {34, 35, 48, 49, 50, 304, 305, 306, 307, 308, 309, 310}


class Bad(Exception):
    pass


def setting(name):
    value = os.environ.get(name, "")
    if not value and FAULT != "default-settings":
        sys.exit(f"{name} is required")
    return value or {"FLOWWATCH_BIND": "127.0.0.1", "FLOWWATCH_EXPORTER": "127.0.0.2"}.get(name, "5s")


def config():
    try:
        bind = ipaddress.IPv4Address(setting("FLOWWATCH_BIND"))
        exporter = ipaddress.IPv4Address(setting("FLOWWATCH_EXPORTER"))
    except ValueError:
        sys.exit("FLOWWATCH_BIND and FLOWWATCH_EXPORTER must be single IPv4 addresses")
    m = re.fullmatch(r"(\d+(?:\.\d+)?)(ms|s|m|h)", setting("FLOWWATCH_INTERVAL"))
    seconds = float(m[1]) * {"ms": .001, "s": 1, "m": 60, "h": 3600}[m[2]] if m else 0
    if not bind.is_loopback or exporter.is_unspecified or not seconds:
        sys.exit("invalid settings")
    return str(bind), str(exporter), seconds


def templates_in(body, options):
    head, found = (6 if options else 4), []
    while len(body) >= head:
        tid, count = struct.unpack_from("!HH", body)
        pos, fields = head, []
        for _ in range(count):
            if pos + 4 > len(body):
                raise Bad
            fid, size = struct.unpack_from("!HH", body, pos)
            pos += 4
            if fid & 0x8000:
                if pos + 4 > len(body):
                    raise Bad
                fid, pos = None, pos + 4
            fields.append((fid, size))
        found.append((tid, fields, options))
        body = body[pos:]
    return found


def records_in(body, fields):
    least = sum(1 if n == 65535 else n for _, n in fields)
    while least and len(body) >= least:
        pos, values = 0, []
        for fid, n in fields:
            if n == 65535:
                n, pos = body[pos], pos + 1
                if n == 255:
                    n, pos = struct.unpack_from("!H", body, pos)[0], pos + 2
            if pos + n > len(body):
                raise Bad
            values.append((fid, body[pos:pos + n]))
            pos += n
        yield values
        body = body[pos:]


def decode(data, known, c):
    if len(data) < 16:
        raise Bad
    version, length, _, _, domain = struct.unpack_from("!HHIII", data)
    if version != 10 or length != len(data):
        raise Bad
    pos, missing = 16, False
    while pos < length:
        if pos + 4 > length:
            raise Bad
        sid, size = struct.unpack_from("!HH", data, pos)
        if size < 4 or pos + size > length:
            raise Bad
        body, pos = data[pos + 4:pos + size], pos + size
        if sid in (2, 3):
            for tid, fields, options in templates_in(body, sid == 3):
                known[domain, tid] = fields, options
                c["templates"] += 1
        elif (domain, sid) not in known:
            missing = True
        else:
            fields, options = known[domain, sid]
            for values in records_in(body, fields):
                on = {fid for fid, raw in values if any(raw)}
                c["options" if options else "records"] += 1
                c["sampling"] += any(fid in SAMPLING for fid, _ in values)
                if not options:
                    c["ipv4"] += bool(on & {8, 12})
                    c["ipv6"] += bool(on & {27, 28})
                    c["vlan"] += bool(on & {58, 59, 243, 254})
                    c["interfaces"] += bool(on & {10, 14})
                    delta = {1, 85} if FAULT == "octet-total" else {1}
                    c["octets"] += sum(int.from_bytes(raw, "big") for fid, raw in values if fid in delta)
    c["missing_template"] += missing


def main():
    bind, exporter, interval = config()
    # The harness takes the UDP socket as the sign of readiness, so it comes last.
    web = http.server.HTTPServer((bind, 0), http.server.BaseHTTPRequestHandler) if FAULT == "web" else None
    extra = None
    if FAULT == "extra-udp":
        extra = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        extra.bind((bind, 0))
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.bind((bind, 2055))
    print("stand-in collector ready", file=sys.stderr, flush=True)
    stopping = []
    if FAULT != "abrupt-stop":
        signal.signal(signal.SIGTERM, lambda *_: stopping.append(1))
    known, c, began = {}, dict.fromkeys(COUNTERS, 0), time.monotonic()

    def emit():
        now = datetime.datetime.now(datetime.timezone.utc)
        row = {"schema": 1, "end_utc": now.strftime("%Y-%m-%dT%H:%M:%SZ"),
               "seconds": round(time.monotonic() - began, 3), **c}
        if not (FAULT == "skip-idle" and not any(c.values())):
            print(json.dumps(row, separators=(",", ":")), flush=True)

    while True:
        left = began + interval - time.monotonic()
        if stopping or left <= 0:
            while select.select([sock], [], [], 0)[0] and stopping:
                receive(sock, exporter, known, c)
            emit()
            if stopping:
                break
            began = time.monotonic()
            if FAULT != "cumulative":
                c = dict.fromkeys(COUNTERS, 0)
        elif select.select([sock], [], [], min(left, 0.1))[0]:
            receive(sock, exporter, known, c)
    sock.close()
    if extra:
        extra.close()
    if web:
        web.server_close()


def receive(sock, exporter, known, c):
    data, (source, _) = sock.recvfrom(65535)
    c["datagrams"] += 1
    if source != exporter and FAULT != "any-source":
        c["rejected"] += 1
        return
    try:
        decode(data, known, c)
    except (Bad, IndexError, struct.error):
        c["invalid"] += 1
        if FAULT == "log-flood":
            print("bad message from", source, file=sys.stderr, flush=True)


if __name__ == "__main__":
    main()
