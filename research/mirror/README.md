# Would a mirror port add useful coverage?

**Recommendation: defer.** Finish the gateway pilot (#7) first. Then run a small mirror pilot only if the owner has a specific question about traffic that never reaches the gateway, and the conditions [below](#pilot-criteria) are met.

- **A mirror of the gateway uplink is not worth building for coverage.** It sees the flows the gateway already exports. In the synthetic comparison it added no flow and more than doubled the total when rows were simply added up.
- **A mirror of access ports does add coverage,** mainly traffic between wired devices in one VLAN. It still misses traffic that stays inside an access point.
- **Application visibility is a weak reason.** Encryption is removing the server name, and storing names needs a new contract and a new privacy decision.
- **The cost is high.** A mirror exposes packet contents to a new machine, can lose copies without notice, and creates duplicates that must be removed before any total is shown.

This paper proposes nothing for a live network. Nothing was captured, mirrored or changed. All figures from the comparison are [generated](RESULTS.md).

## What each source can see

"Gateway" means IPFIX from one gateway. "Mirror" means a passive sensor on a copy of switch ports.

| Traffic | Gateway | Mirror of the gateway uplink | Mirror of access ports |
| --- | --- | --- | --- |
| Same VLAN, both wired | Not seen if switched locally | Not seen | Seen for mirrored ports |
| Same VLAN, same access point | Not seen if the access point forwards it | Not seen | Not seen |
| Same VLAN, wired to wireless | Not seen if switched locally | Not seen | Seen if either port is mirrored |
| Routed by the gateway | Expected | Seen twice, before and after routing | Seen, possibly at both ends |
| Routed by a layer 3 switch | Not seen | Not seen | Seen for mirrored ports |
| Internet | Expected | Seen once | Seen for mirrored ports |
| Replies over another router | Not seen | Not seen | Seen at the device's port, if outbound copies are included |
| Inside a VPN or tunnel | Tunnel, plus the contents if the gateway is an endpoint | Tunnel only | Tunnel only |

"Expected" is an assumption until #7 confirms what this gateway exports. Sampling, hardware offload and logging settings could all leave records out. The [pilot runbook](../../docs/pilot.md) already warns that traffic within a VLAN can bypass the gateway.

**Not seeing traffic is not evidence that there was none.** A view built on either source must say which links it covers.

### Encryption

Both sources still see addresses, ports, times and volume, which is what flow v1 records. Only names are affected:

| Evidence | What it supports |
| --- | --- |
| Port number | A guess at the protocol. Many applications share port 443. |
| Server name in a TLS or QUIC handshake | What the client asked for. Not proof of the application or of who answered. |
| Encrypted Client Hello ([RFC 9849](https://www.rfc-editor.org/info/rfc9849), March 2026) | No real server name. A visible outer name must not be reported as the destination. |
| Classification from traffic patterns | A probability from one tool version, never a fact. |

## What the comparison shows

[`compare.py`](compare.py) generates six transfers (12 flows, 36.7 MB), derives what each design would report as flow v1 rows, and reconciles them without access to the truth.

| Design | Added up | Reconciled | Flows right, of 12 |
| --- | --- | --- | --- |
| Gateway only | 19.4 MB | 19.4 MB | 7 |
| + gateway uplink | 44.3 MB | 19.4 MB | 7 |
| + access ports, inbound copies | 34.0 MB | 27.6 MB | 9 |
| + access ports, both directions | 66.7 MB | 41.8 MB | 8, and 2 counted double |
| + internet side of NAT | 33.3 MB | 33.3 MB | 7, and 5 invented |

These numbers depend on the invented mix. The pattern does not:

1. **Adding sources up is always wrong** once they overlap.
2. **Copy each packet once.** With both directions mirrored, same-VLAN packets are copied on entry and on exit. The sensor reports double the volume, and no second source exists to reveal it. Inbound copies only avoid this, but miss replies that enter through an unmirrored port.
3. **Stay inside NAT.** Outside it the addresses differ, and flow v1 deliberately omits the translated ones, so the copies cannot be matched.
4. **A lossy sensor gives lower bounds.** With 20% of copies lost, the two same-VLAN flows came out at 80% of their volume.

### Preventing double counts

Give each sensor its own `exporter_id`. The flow v1 replay key only removes repeats from the same exporter, so overlap needs a separate rule:

1. Remove replays within each exporter using the contract's key.
2. Group rows by addresses, ports and protocol, for as long as the gaps stay under 5 seconds.
3. Within one exporter, add up the parts of a long flow. If it appears in several VLANs with equal volume, count one.
4. **Across exporters, never add.** Take the gateway's count if it has the flow, otherwise the sensor's.
5. Use the other source only to set the label.

| Label | Meaning |
| --- | --- |
| `corroborated` | Two points agree within 2% |
| `single source` | One point saw it, or the other was losing copies. Can still be wrong. |
| `conflicting` | Two points, or two VLANs at one point, disagree. The preferred count is kept and flagged. |
| `at least` | Only a sensor that was losing copies saw it |
| `unusable` | Sampled, or missing identity, time or volume. Listed, not counted. |

The 5 seconds and 2% are starting values for a pilot, not measurements. Known limits of the rule:

- Private addresses reused in two VLANs look like one routed flow.
- Real exporters cut long flows at different moments, so totals should be compared over complete flows, not per window.
- Volume must mean the same at both points. The IPFIX octet count covers IP packets, not Ethernet frames.
- ICMP without ports is `unusable` here.

### Losing copies

A full-duplex 1 Gbit/s link can carry 2 Gbit/s, but a mirror port of the same speed can only send 1. A generated example with an assumed 1.5 MB buffer:

| Load, Mbit/s | Copies lost |
| --- | --- |
| 450 in each direction | 0% |
| 600 in each direction | 16% |
| 1,000 in each direction | 49% |
| Four ports, 200 in each direction | 37% |
| Average 400, in bursts of 50 ms at 2,000 | 38% |

The last row matters most: an average that looks safe can still lose a third. Real buffers are shared and vary by switch. Cisco's community documentation describes the same effect, with copies dropped at the mirror port while normal traffic is forwarded.

## If a sensor were built

| Topic | Assessment |
| --- | --- |
| **Placement** | Inbound copies from a few chosen wired ports, inside NAT. One mirror per question. A tap avoids mirror-port loss but only covers one link. |
| **Switch support** | Unconfirmed. Users report that UniFi switches mirror one source port to one destination, and guides show no choice of direction. If so, **the design that worked best here may not be possible**, and one port in both directions is the realistic option. |
| **Processing** | Packets are read in memory and turned into flow records on the sensor. No packet files, payload fields or names. Full packet capture stays out of scope. |
| **CPU** | Security Onion's documentation gives "a very rough ballpark" of 200 Mbit/s per Zeek or Suricata worker. Both directions of a busy 1 Gbit/s link would then need about 10. A plain flow meter should need less, but this is unmeasured. The collector is not the limit: our [benchmark](../../bench/collector/RESULTS.md) suggests staying below 5,000 datagrams per second. |
| **Privacy** | The largest change. The sensor's interface receives message contents and names of everyone on the mirrored ports, including people who never use FlowWatch. The [privacy policy](../../docs/architecture/privacy.md) covers gateway export and does not approve this. It needs its own owner decision, an isolated host, disabled crash dumps and swap, and a tested off switch. |

### Software options

| Tool | License | Fit |
| --- | --- | --- |
| softflowd | BSD-style | Exports IPFIX flow records only. **Closest match** to metadata-only processing. |
| Zeek | BSD | Rich logs, including names. Needs an adapter and strict field removal. |
| Suricata | GPL v2 | Alerts and flow logs. Needs an adapter. More than this question requires. |
| nDPI | LGPL v3, with some components dual licensed | Application labels. For-profit use of the dual-licensed components needs a commercial license. ntop names the DNS, QUIC and TLS dissectors. |
| nProbe | Commercial, per system | IPFIX with application labels. |

Check the license terms again before adopting any of these. None was installed or tested.

### Fit with flow v1

| Need | Flow v1 today |
| --- | --- |
| Addresses, ports, protocol, times, volume, VLAN | Fits unchanged. The generated rows pass the contract's checker. |
| Telling sensors apart | Fits, with one `exporter_id` each |
| **Which links a source covers** | Needs deployment metadata outside flow rows |
| **Copies lost, by time** | Needs a new health record. IPFIX has elements for dropped and ignored packets, but flow v1 does not map them. |
| **Confidence labels** | Needs a field in the read API. It is a conclusion from several rows, not evidence in one. |
| **Application or server name** | Needs a new contract version. Flow v1 excludes names and drops vendor-specific fields. |
| **MAC addresses** | Needs a new contract version and approval as identity data |

The collector accepts one exporter per process, so a sensor needs its own collector instance and address. The two summary v1 streams must never be added up, because summaries cannot be reconciled.

## Pilot criteria

**Start only if all of these hold:**

- [ ] #7 is complete, and the owner has a written question that gateway export demonstrably cannot answer.
- [ ] That traffic crosses a wired port that can be mirrored. Traffic within an access point does not qualify.
- [ ] The switch model's official documentation confirms how many ports and which directions it can mirror, and the effect on forwarding.
- [ ] Expected peak load, both directions together, stays below half the mirror port's speed.
- [ ] The owner has approved the sensor, its ports, the people affected and an end date. The privacy policy covers packet access.
- [ ] Reconciliation and sensor health exist in a tested form, and synthetic traffic has passed through the chosen tool in the lab.

**Proposed pass marks, over 7 days on one port:**

| Check | Pass |
| --- | --- |
| Lost copies, counted at the switch and the sensor | Below 0.1%, and every loss visible |
| Flows seen by both sources | At least 95% agree within 2% |
| Known test transfers within one VLAN | All found, each counted once |
| Packet contents or names on disk or in logs | None |
| Switch forwarding errors or added load | No measurable change |
| The owner's question | Answered, in a way the gateway could not |

**Stop** at once on any effect on forwarding, any stored contents, or unexplained loss. **Decline** for good if the question turns out to be about wireless traffic or application names only. For names, DNS evidence (#37) is less intrusive.

## Checks

Python 3.11 or later, no packages, no network:

```sh
python3 -m unittest discover -s research/mirror
python3 research/mirror/compare.py | diff - research/mirror/RESULTS.md
```

To check the generated rows against flow v1, with Go installed:

```sh
python3 research/mirror/compare.py --rows > /tmp/mirror-rows.jsonl
(cd contracts/flow-v1 && go run . /tmp/mirror-rows.jsonl)
```

These checks do not run in CI.

**Untested:** any real switch, gateway, sensor or tool. The model treats losses as evenly spread, although real losses hit bursts and can remove whole flows. It covers IPv4 with six transfers and does not simulate wrongly ordered or late exports.

## Sources

Official pages at the RFC Editor, IANA, Cisco, Ubiquiti and ntop could not be opened from the environment where this was written. Claims marked "search" rest on search excerpts and should be read at the source before a pilot decision.

| Claim | Source | Checked |
| --- | --- | --- |
| Sensor throughput, and collecting inside NAT | [Security Onion hardware guide](https://github.com/Security-Onion-Solutions/securityonion-docs/blob/2.4/hardware.rst) | Read |
| Licenses of [Zeek](https://github.com/zeek/zeek/blob/master/COPYING), [Suricata](https://github.com/OISF/suricata/blob/main-8.0.x/LICENSE), [softflowd](https://github.com/irino/softflowd/blob/master/LICENSE), [nDPI](https://github.com/ntop/nDPI) | License files | Read |
| nDPI's for-profit terms | [nDPI licensing terms](https://github.com/ntop/nDPI/blob/dev/README.license.md) | Read |
| Which nDPI dissectors are affected, nProbe's license | [ntop announcement](https://www.ntop.org/?p=46293), [ntop licensing FAQ](https://www.ntop.org/faq/what-is-your-software-licensing-model/) | Search |
| Encrypted Client Hello hides the server name | [RFC 9849](https://www.rfc-editor.org/info/rfc9849) | Search |
| Mirror ports drop copies when oversubscribed, and can copy a packet twice | [Cisco community document](https://community.cisco.com/t5/networking-documents/performance-issues-occur-due-to-span-or-rspan-configuration-in-a/ta-p/3126959) | Search |
| UniFi mirrors one port to one port | [User forum](https://forums.lawrencesystems.com/t/unifi-switch-port-mirroring-question/20040) | Search, unofficial and possibly outdated |
| Other flow tools match duplicates by VLAN, protocol, addresses and ports | [ntop on deduplication](https://www.ntop.org/?p=45382) | Search |
