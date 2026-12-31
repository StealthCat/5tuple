# FlowWatch summary v1

One compact JSON object per line on stdout. Each row is an independent window, including idle windows. The collector emits a final, potentially shorter row on graceful shutdown. No header, addresses, exporter IDs or flow-level records. Keep operational errors on stderr.

Synthetic 60-second example

```json
{"schema":1,"end_utc":"2026-12-01T12:01:00Z","seconds":60,"datagrams":22,"rejected":1,"invalid":1,"missing_template":2,"templates":3,"options":1,"records":104,"ipv4":81,"ipv6":22,"vlan":0,"interfaces":90,"sampling":1,"octets":532400}
```

- `end_utc` is RFC 3339 UTC. `seconds` is elapsed time, possibly fractional and always above zero. Other fields are non-negative integers up to 2^64 - 1. Every field shown is required: an absent field is an error, not zero. Reject unsupported schema versions. Ignore unknown keys.
- `datagrams` counts all received UDP datagrams. `rejected` counts those from other source IPs, discarded before decoding. `invalid` counts malformed or unsupported messages from the configured IP. `missing_template` counts messages with one or more unknown templates. Other decodable sets in such messages still count.
- `templates` counts template records received, including refreshes and options templates. `options` counts decoded options data records. `records` counts decoded ordinary data records, not unique connections.
- `ipv4` and `ipv6` count records with at least one nonzero standard source or destination address in that family. They need not sum to records. `vlan` and `interfaces` count records with a nonzero standard VLAN or interface identifier, respectively.
- `sampling` counts ordinary or options records with recognized sampling metadata. Zero means no such metadata observed. It says nothing about whether the gateway samples.
- `octets` sums standard forward octetDeltaCount only. Zero can mean absent. Never scale to link throughput, infer traffic direction or treat as billable usage. UDP losses before receipt are invisible.

The pilot supports one exporter per process. The summary does not identify hosts, destinations, VLAN numbers or apps. Never invent those from aggregate counts.

## Exact integers in browsers

Counts are unsigned 64-bit integers, but a JavaScript number is exact only up to 9007199254740991 (2^53 - 1). `JSON.parse` silently rounds larger values: 9007199254740993 becomes 9007199254740992. In one window only `octets` could plausibly get that large, and a corrupt exporter counter can produce it.

A browser must do one of these. It must never show the rounded value as exact.

- Read the original digits into a `BigInt`, for example with the `context.source` argument of a `JSON.parse` reviver where available.
- Check each parsed count with `Number.isSafeInteger`, then clearly flag any unsupported count. When only `octets` exceeds safe precision, show it as unavailable and keep the other measurements.

Adding many windows can pass the same limit even when each row is safe.

## Window interpretation

- A structurally incomplete or invalid row is excluded and reported with its line number. Never fill missing measurements with zeros.
- A gap means coverage is unknown. It does not prove a collector restart. No run identifier is required in v1. Any future optional identifier should be opaque, with no device or site identity.
- The pilot viewer warns when the newest usable window is older than the greater of two minutes and three typical intervals. This is a file freshness policy, independent of schema validity and gateway health.

## Checking conformance

[`contracts/summary-v1`](../contracts/summary-v1/README.md) holds the JSON Schema, valid and invalid cases, and a command that checks them along with real collector output.
