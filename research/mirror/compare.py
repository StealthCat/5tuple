#!/usr/bin/env python3
"""Compare gateway export with hypothetical mirror ports on generated traffic.

Everything here is invented: a small network, six transfers and what each
observation point would report about them. Nothing is captured or sent.

  compare.py           print the comparison as Markdown (saved in RESULTS.md)
  compare.py --rows    print the observations as flow v1 rows
"""
import datetime
import json
import sys
from collections import defaultdict

GATEWAY = "0" * 31 + "1"
SENSOR = "0" * 31 + "2"
TOLERANCE = 0.02  # agreement needed between two observation points
GAP = 5           # seconds of silence before the same ports are a new flow
EPOCH = datetime.datetime(2026, 1, 1, tzinfo=datetime.timezone.utc)

# --- Invented traffic -------------------------------------------------------
# A flow is one direction of a transfer. `path` lists the links each of its
# packets crosses and the VLAN there. "gateway" stands for being routed.
CLIENT, PEER, SERVER, ROAMER = "192.0.2.10", "192.0.2.11", "198.51.100.20", "192.0.2.12"
WEB, HIDDEN, REMOTE, PUBLIC = "203.0.113.80", "203.0.113.81", "203.0.113.82", "203.0.113.1"

CASES = {
    "Same VLAN, wired": [
        (CLIENT, PEER, 50001, 445, 6, 8_000_000, [("client-in", 10), ("peer-out", 10)]),
        (PEER, CLIENT, 445, 50001, 6, 200_000, [("peer-in", 10), ("client-out", 10)]),
    ],
    "Same VLAN, same access point": [
        (ROAMER, "192.0.2.13", 50002, 445, 6, 3_000_000, []),
        ("192.0.2.13", ROAMER, 445, 50002, 6, 100_000, []),
    ],
    "Routed between VLANs": [
        (CLIENT, SERVER, 50003, 443, 6, 5_000_000,
         [("client-in", 10), ("uplink", 10), ("gateway", None), ("uplink", 20), ("server-out", 20)]),
        (SERVER, CLIENT, 443, 50003, 6, 500_000,
         [("server-in", 20), ("uplink", 20), ("gateway", None), ("uplink", 10), ("client-out", 10)]),
    ],
    "Internet, server name visible": [
        (CLIENT, WEB, 50004, 443, 6, 300_000, [("client-in", 10), ("uplink", 10), ("gateway", None), ("wan", None)]),
        (WEB, CLIENT, 443, 50004, 6, 9_000_000, [("wan", None), ("gateway", None), ("uplink", 10), ("client-out", 10)]),
    ],
    "Internet, server name encrypted": [
        (CLIENT, HIDDEN, 50005, 443, 17, 200_000, [("client-in", 10), ("uplink", 10), ("gateway", None), ("wan", None)]),
        (HIDDEN, CLIENT, 443, 50005, 17, 4_000_000, [("wan", None), ("gateway", None), ("uplink", 10), ("client-out", 10)]),
    ],
    # Replies arrive over a second router that neither exports nor is mirrored.
    "Asymmetric, replies elsewhere": [
        (CLIENT, REMOTE, 50006, 443, 6, 400_000, [("client-in", 10), ("uplink", 10), ("gateway", None), ("wan", None)]),
        (REMOTE, CLIENT, 443, 50006, 6, 6_000_000, [("client-out", 10)]),
    ],
}

ACCESS = {f"{port}-{way}" for port in ("client", "peer", "server") for way in ("in", "out")}

# What each hypothetical mirror copies to the sensor, and the share that arrives.
DESIGNS = {
    "Gateway export only": (set(), 1.0),
    "+ gateway uplink": ({"uplink"}, 1.0),
    "+ access ports, inbound copies": ({p for p in ACCESS if p.endswith("-in")}, 1.0),
    "+ access ports, both directions": (ACCESS, 1.0),
    "+ internet side of NAT": ({"wan"}, 1.0),
    "+ inbound copies, 20% lost": ({p for p in ACCESS if p.endswith("-in")}, 0.8),
}


def stamp(second):
    return (EPOCH + datetime.timedelta(seconds=second)).strftime("%Y-%m-%dT%H:%M:%SZ")


def row(exporter, number, flow, start, end, octets, vlan=None):
    src, dst, sport, dport, protocol = flow
    fields = {"start_utc": stamp(start), "end_utc": stamp(end), "family": 4, "src_addr": src, "dst_addr": dst,
              "src_port": sport, "dst_port": dport, "protocol": protocol, "bytes_delta": str(octets)}
    if vlan is not None:
        fields["ingress_vlan"] = vlan
    return {"schema": "flow-v1", "kind": "flow", "exporter_id": exporter, "session_id": "0" * 30 + exporter[-1] * 2,
            "observation_domain": 1, "template_id": 256, "template_revision": 1, "export_utc": stamp(end + 1),
            "received_utc": stamp(end + 1), "sequence": number, "set_index": 0, "record_index": 0, "flow": fields}


def translated(flow):
    return tuple(PUBLIC if a in (CLIENT, PEER) else a for a in flow[:2]) + tuple(flow[2:])


def observe(links, arriving=1.0):
    """The rows a gateway and one sensor would export for all cases."""
    rows = []
    for number, (*flow, octets, path) in enumerate(f for flows in CASES.values() for f in flows):
        start = 60 * number
        if "gateway" in dict(path):
            # Long flows are exported in parts. The parts are to be added up.
            first = octets // 3
            rows.append(row(GATEWAY, 2 * number, flow, start, start + 20, first))
            rows.append(row(GATEWAY, 2 * number + 1, flow, start + 20, start + 50, octets - first))
        # The sensor keeps VLANs apart but adds up copies it cannot tell apart.
        copies = defaultdict(int)
        for link, vlan in path:
            if link in links:
                copies[tuple(translated(flow) if link == "wan" else flow), vlan] += int(octets * arriving)
        for i, ((seen, vlan), total) in enumerate(copies.items()):
            rows.append(row(SENSOR, 10 * number + i, seen, start, start + 50, total, vlan))
    return rows


# --- Reconciliation ---------------------------------------------------------
# Uses only flow v1 fields and knowledge of the deployment, never the truth.

def seconds(text):
    return datetime.datetime.fromisoformat(text.replace("Z", "+00:00")).timestamp()


def agree(a, b):
    return abs(a - b) <= TOLERANCE * max(a, b)


def reconcile(rows, primary=GATEWAY, lossy=()):
    """Count each flow at one observation point only.

    Returns (tuple, octets, label, points) per flow. Rows whose identity, time
    or volume is incomplete are not counted and get the label "unusable".
    """
    seen, groups, results = set(), defaultdict(list), []
    for r in rows:
        replay = tuple(r[k] for k in ("exporter_id", "session_id", "observation_domain", "export_utc",
                                      "sequence", "set_index", "record_index"))
        if replay in seen:
            continue
        seen.add(replay)
        f = r["flow"]
        key = tuple(f.get(k) for k in ("family", "src_addr", "dst_addr", "src_port", "dst_port", "protocol"))
        needed = key + tuple(f.get(k) for k in ("start_utc", "end_utc", "bytes_delta"))
        if "sampling" in f or any(v in (None, "unknown", "unsupported") for v in needed):
            results.append((key, None, "unusable", {r["exporter_id"]}))
            continue
        groups[key].append((seconds(f["start_utc"]), seconds(f["end_utc"]), r))
    for key, items in groups.items():
        items.sort(key=lambda i: i[:2])
        flows, end = [], None
        for start, stop, r in items:
            if end is None or start > end + GAP:
                flows.append([])
                end = stop
            end = max(end, stop)
            flows[-1].append(r)
        results += [(key, *judge(rows, primary, lossy)) for rows in flows]
    return results


def judge(rows, primary, lossy):
    per_vlan = defaultdict(lambda: defaultdict(int))
    for r in rows:
        per_vlan[r["exporter_id"]][r["flow"].get("ingress_vlan")] += int(r["flow"]["bytes_delta"])
    # One point seeing a flow in two VLANs saw it before and after routing.
    consistent = {e: all(agree(v, max(vlans.values())) for v in vlans.values()) for e, vlans in per_vlan.items()}
    totals = {e: max(vlans.values()) for e, vlans in per_vlan.items()}
    chosen = primary if primary in totals else min(totals)
    others = [e for e in totals if e != chosen]
    points = set(totals)
    if chosen in lossy:
        label = "at least"
    elif not consistent[chosen] or any(e not in lossy and not (consistent[e] and agree(totals[e], totals[chosen])) for e in others):
        label = "conflicting"
    elif any(e not in lossy for e in others):
        label = "corroborated"
    else:
        label = "single source"
    return totals[chosen], label, points


# --- Mirror capacity --------------------------------------------------------

def mirror_loss(offered, capacity=1000, buffer_mb=1.5):
    """Share of traffic a mirror port loses. `offered` is Mbit/s per ms."""
    limit, queue, lost = buffer_mb * 8, 0.0, 0.0
    for rate in offered:
        queue = max(0.0, queue + (rate - capacity) / 1000)
        if queue > limit:
            lost += queue - limit
            queue = limit
    return lost / (sum(offered) / 1000)


LOADS = {
    "One direction at 900": [900] * 1000,
    "Both directions at 450": [900] * 1000,
    "Both directions at 600": [1200] * 1000,
    "Both directions at 1000": [2000] * 1000,
    "Average 400: 4 bursts of 50 ms at 2000": ([2000] * 50 + [0] * 200) * 4,
    "Average 400: 40 bursts of 5 ms at 2000": ([2000] * 5 + [0] * 20) * 40,
    "Four ports, each both directions at 200": [1600] * 1000,
}


# --- Report -----------------------------------------------------------------

def truth():
    return {(4, *f[:5]): f[5] for flows in CASES.values() for f in flows}


def summary(name):
    links, arriving = DESIGNS[name]
    rows = observe(links, arriving)
    results = reconcile(rows, lossy=() if arriving == 1 else (SENSOR,))
    naive = sum(int(r["flow"]["bytes_delta"]) for r in rows)
    return rows, results, naive, sum(o for _, o, _, _ in results if o is not None)


def report():
    real = truth()
    total = sum(real.values())
    mb = lambda n: f"{n / 1e6:.1f}"
    out = ["<!-- Generated by compare.py. Do not edit. -->", "# Synthetic comparison", "",
           "All traffic, addresses and loads are invented. See [the paper](README.md) for what follows from this.", "",
           "## Volume by design", "",
           f"The generated traffic is {mb(total)} MB. \"Added up\" sums every row. \"Reconciled\" counts each flow once.", "",
           "| Design | Added up, MB | Reconciled, MB | Flows right | Flows wrong | Flows missed | Flows invented |",
           "| --- | --- | --- | --- | --- | --- | --- |"]
    for name in DESIGNS:
        _, results, naive, counted = summary(name)
        found = {key: octets for key, octets, _, _ in results}
        right = sum(agree(found[k], v) for k, v in real.items() if k in found)
        known = sum(k in found for k in real)
        out.append(f"| {name} | {mb(naive)} | {mb(counted)} | {right} | {known - right} | {len(real) - known} | {len(found) - known} |")
    shown = ["Gateway export only", "+ gateway uplink", "+ access ports, inbound copies",
             "+ access ports, both directions", "+ inbound copies, 20% lost"]
    out += ["", "## Labels by case", "",
            "Request direction, then reply. Percentages show a reconciled count that differs from the truth.", "",
            "| Case | " + " | ".join(shown) + " |", "| --- |" + " --- |" * len(shown)]
    tables = {name: {k: (o, label) for k, o, label, _ in summary(name)[1]} for name in shown}
    for case, flows in CASES.items():
        cells = []
        for name in shown:
            parts = []
            for f in flows:
                octets, label = tables[name].get((4, *f[:5]), (None, "not seen"))
                if octets is not None and not agree(octets, f[5]):
                    label += f" ({octets / f[5]:.0%})"
                parts.append(label)
            cells.append(parts[0] if parts[0] == parts[1] else " / ".join(parts))
        out.append(f"| {case} | " + " | ".join(cells) + " |")
    out += ["", "## Mirror port loss", "",
            "One second of traffic copied to a 1,000 Mbit/s mirror port with an assumed 1.5 MB buffer. Loads in Mbit/s.", "",
            "| Load | Copies lost |", "| --- | --- |"]
    out += [f"| {name} | {mirror_loss(load):.0%} |" for name, load in LOADS.items()]
    return "\n".join(out) + "\n"


if __name__ == "__main__":
    if sys.argv[1:] == ["--rows"]:
        for links, arriving in DESIGNS.values():
            for r in observe(links, arriving):
                print(json.dumps(r, separators=(",", ":")))
    elif sys.argv[1:]:
        sys.exit(__doc__)
    else:
        print(report(), end="")
