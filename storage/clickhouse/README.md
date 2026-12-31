# Detailed history in ClickHouse

Optional storage for [flow v1](../../contracts/flow-v1/README.md) events and their hourly and daily totals. It is off by default, and nothing in this repository starts it. [`flowwatch-store`](../../services/writer/README.md) applies the schema, writes events and enforces expiry.

These are activity records. Read the [privacy policy](../../docs/architecture/privacy.md) before turning this on.

## What is kept

| Tier | Content | Limit | Deleted |
|---|---|---|---|
| `events` | Every flow v1 field | 2 to 24 hours | Whole hours, 5 minutes before the hour's **first** possible event reaches the limit |
| `hourly` | Totals per exporter, direction and sampling state | 3 to 30 days | Whole days, counted from the start of the day |
| `daily` | The same per day | 3 to 30 days | Whole days, counted from the end of the day |

There is no default limit: all three must be given. The database refuses values above the limits as well. Because hours go as a whole, a limit of 24 hours keeps an event for 23 to 24 hours. Times are UTC observation times: flow end, else flow start, else export time. `observed_from` says which.

The totals contain no addresses, ports, VLANs, interfaces or sessions. They are split by `exporter_id`, the random ID of the monitored gateway.

**Expiry** works in three layers. Views hide data at its deadline or as soon as storage is disabled. `flowwatch-store maintain` deletes it, normally before the deadline. If that stops, the writer stops within 5 minutes and the tables' own TTL deletes what is left, though later. A longer limit never extends data already stored.

## How totals stay correct

- Repeated deliveries are stored, then collapse. Totals are recalculated for whole hours from distinct events, so replays, late arrivals and restarts cannot count twice. There is deliberately no materialized view, because it would count each insert.
- If one replay key arrives with different content, the first delivery counts. `live_conflicts` lists the key.
- Traffic is stored as observed and never scaled. Totals are split by sampling state, so unknown sampling stays separate from sampled traffic.
- `flows_with_bytes` and `flows_with_packets` say how many flows had a counter. Missing counters are not zero.
- `*_total` counters are stored but never added up.
- Ingress and egress can describe the same traffic. Do not add them.

## Accounts

Migrations create roles, not users. Give each program its own user with one role.

| Role | May |
|---|---|
| `flowwatch_writer` | Insert events; read the policy and the last maintenance time |
| `flowwatch_maintenance` | Read and delete events; replace totals |
| `flowwatch_policy` | Change the policy and empty the tables, but not read them |
| `flowwatch_read_totals` | Read `live_hourly` and `live_daily` |
| `flowwatch_read_flows` | Read `live_flows` and `live_conflicts` |

Migrations need an administrator. Do not use that account for anything else.

## Server

Mount [`server/flowwatch.xml`](server/flowwatch.xml) into `/etc/clickhouse-server/config.d/`. It turns off query logs and all but fatal messages, because both can contain addresses. Tested with ClickHouse 25.8.

Keep the server on a private network with no published port, use TLS unless it is on the same host, and encrypt the volume. Do not back up or snapshot the volume: copies would outlive the limits.

## Migrations

Files in `migrations/` run in name order and are recorded with a checksum. ClickHouse cannot roll back a schema change, so an interrupted migration runs again from its start. **Every statement must be safe to repeat.** End each with `;` at the end of a line. Never edit a file after it is merged; add a new one.

## Sizing

```bash
flowwatch-store size -records-per-second 100 -raw-hours 24 -hourly-days 30 -daily-days 30
```

`-records-per-second` is the average rate of flow *records*, not packets or datagrams. The calculation is:

```text
events = records per second x 3600 x raw hours x bytes per event
totals = series x bytes per total x (24 x hourly days + daily days + 1)
volume = ((events + totals) x 2 + 2 GB) / 0.9
```

The factor 2 leaves room for merges. The database refuses events when less than 10% of the volume is free, which keeps space for totals and deletion.

| Average records/s | Events, 24 hours | Volume |
|---:|---:|---:|
| 10 | 0.05 GB | 2.4 GB |
| 100 | 0.52 GB | 3.4 GB |
| 1,000 | 5.2 GB | 14 GB |
| 5,000 | 26 GB | 60 GB |

The default of 60 bytes per event comes from a [measurement](../../services/writer/README.md#results) with random synthetic flows. Records with more fields need more. Once real storage is approved, divide `bytes_on_disk` by `rows` from `system.parts` and pass it as `-raw-bytes`. The 200 bytes per total are an assumption on the high side, not a measurement; totals are small either way.
