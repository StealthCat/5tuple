# Detailed history in ClickHouse

Optional storage for [flow v1](../../contracts/flow-v1/README.md) events and their hourly and daily totals. It is off by default, and nothing in this repository starts it. [`flowwatch-store`](../../services/writer/README.md) applies the schema, writes events and enforces expiry.

These are activity records. Read the [privacy policy](../../docs/architecture/privacy.md) before turning this on.

## What is kept

| Tier | Content | Limit | Deleted |
|---|---|---|---|
| `events` | Every flow v1 field | 2 to 24 hours | Whole hours, 5 minutes before the hour's **first** possible event reaches the limit |
| `hourly` | Totals per [verified gateway](#exporters), direction and sampling state | 3 to 30 days | Whole days, counted from the start of the day |
| `daily` | The same per day | 3 to 30 days | Whole days, counted from the end of the day |

There is no default limit: all three must be given. The database refuses values above the limits as well. Because hours go as a whole, a limit of 24 hours keeps an event for 23 to 24 hours. Times are UTC observation times: flow end, else flow start, else export time. `observed_from` says which.

The totals contain no addresses, ports, VLANs, interfaces or sessions.

**Expiry** works in three layers. Views hide data at its deadline or as soon as storage is disabled. `flowwatch-store maintain` deletes it, normally before the deadline. If that stops, the writer stops within 5 minutes and the tables' own TTL deletes what is left, though later.

**Changing a limit** takes effect with the change itself, without waiting for maintenance. Each limit applies to every hour or day that started before the limit was replaced, and the shortest one wins. So a longer limit brings nothing back, and events for an hour that has expired are refused. The rule is computed from the policy history, in the view `cutoffs` and in the program; a test compares the two.

## Exporters

An exporter is not assumed to be a gateway. It could be one person's device, and its totals would then describe that person. So:

| Exporter | Hourly totals | Daily totals | Who may read them |
|---|---|---|---|
| Verified gateway | Stored for the configured 3 to 30 days | The same | `flowwatch_read_totals` |
| Any other, which is the default | `live_unverified_hourly`, calculated from the events on each read and never stored. Gone with the events, within 24 hours | None | `flowwatch_read_flows` |

An operator confirms a gateway with `flowwatch-store gateway -verify ID`. Do this only if the exporter serves a whole site. The program cannot check it, and nothing in a flow record can verify an exporter.

`gateway -remove ID` takes it back. The stored totals of that exporter are hidden at once, and maintenance deletes them. Totals start with the events still stored at the time of verification, so the first day can be incomplete. `disable` keeps the list of gateways but no activity data.

**Why not a combined total for unverified exporters?** With only one such exporter, the combined total would still be that person's.

## How totals stay correct

- Writers can only add events to `incoming`. Maintenance checks every replay key and copies the **first** delivery to `events`, which is what views and totals use. So an event becomes visible at the next maintenance run, normally within 10 seconds.
- Repeats are ignored. If one replay key arrives with different content, `live_conflicts` lists the key and the later delivery is not stored as an event.
- Totals are recalculated for whole hours, so late arrivals and restarts cannot count twice. There is deliberately no materialized view, because it would count each insert.
- Traffic is stored as observed and never scaled. Totals are split by sampling state, so unknown sampling stays separate from sampled traffic.
- `flows_with_bytes` and `flows_with_packets` say how many flows had a counter. Missing counters are not zero.
- `*_total` counters are stored but never added up.
- Ingress and egress can describe the same traffic. Do not add them.

### Conflicts across hours

Two deliveries of one replay key can name different observation hours, and the first one's hour then expires first. The second must not take its place:

- **It was already stored:** it cannot, because it never got into `events`. This holds even if maintenance is down and the database deletes the expired hour by itself.
- **It arrives after the expiry:** nothing shows any more whether it is a repeat. Keeping replay keys longer would tell, but they are restricted detail that must go within 24 hours. Instead, the table `hours` keeps the latest export time per hour, without an exporter or key. Maintenance refuses every event exported up to the latest such time among expired hours, and counts it as `events_refused_as_possible_replay`.

**The cost:** an unrelated event that arrives almost a full retention period late can be refused too. If an exporter sends a flow long after it ended, that window grows by the same delay. This is deliberate: a refused event is counted and visible, while a double count is not.

## Accounts

Migrations create roles, not users. Give each program its own user with one role.

| Role | May |
|---|---|
| `flowwatch_writer` | Insert into `incoming`; read the policy and the last maintenance time |
| `flowwatch_maintenance` | Check, copy and delete events; replace totals; read the gateway list |
| `flowwatch_policy` | Change the policy and the gateway list; empty the other tables, but not read them |
| `flowwatch_read_totals` | Read `live_hourly` and `live_daily` |
| `flowwatch_read_flows` | Read `live_flows`, `live_conflicts` and `live_unverified_hourly` |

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
