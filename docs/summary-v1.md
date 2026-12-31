# FlowWatch summary v1

One compact JSON object per line on stdout. Each row is an independent window, including idle windows. The collector emits a final, potentially shorter row on graceful shutdown. No header, addresses, exporter IDs or flow-level records. Keep operational errors on stderr.

Synthetic 60-second example

```json
{"schema":1,"end_utc":"2026-12-01T12:01:00Z","seconds":60,"datagrams":22,"rejected":1,"invalid":1,"missing_template":2,"templates":3,"options":1,"records":104,"ipv4":81,"ipv6":22,"vlan":0,"interfaces":90,"sampling":1,"octets":532400}
```

- `end_utc` is RFC 3339 UTC. `seconds` is elapsed time, possibly fractional. Other fields are non-negative integers. Reject unsupported schema versions. Ignore unknown keys.
- `datagrams` counts all received UDP datagrams. `rejected` counts those from other source IPs, discarded before decoding. `invalid` counts malformed or unsupported messages from the configured IP. `missing_template` counts messages with one or more unknown templates. Other decodable sets in such messages still count.
- `templates` counts template records received, including refreshes and options templates. `options` counts decoded options data records. `records` counts decoded ordinary data records, not unique connections.
- `ipv4` and `ipv6` count records with at least one nonzero standard source or destination address in that family. They need not sum to records. `vlan` and `interfaces` count records with a nonzero standard VLAN or interface identifier, respectively.
- `sampling` counts ordinary or options records with recognized sampling metadata. Zero means no such metadata observed. It says nothing about whether the gateway samples.
- `octets` sums standard forward octetDeltaCount only. Zero can mean absent. Never scale to link throughput, infer traffic direction or treat as billable usage. UDP losses before receipt are invisible.

The pilot supports one exporter per process. The summary does not identify hosts, destinations, VLAN numbers or apps. Never invent those from aggregate counts.
