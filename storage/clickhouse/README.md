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

**Expiry** works in three layers. Views hide data at its deadline or as soon as the database's policy is off. [The detail record](#the-detail-record) also blocks while the database is away. `flowwatch-store maintain` deletes it, normally before the deadline. If that stops, the writer stops within 5 minutes and the tables' own TTL deletes what is left, though later.

**Changing a limit** takes effect with the change itself, without waiting for maintenance. Each limit applies to every hour or day that started before the limit was replaced, and the shortest one wins. So a longer limit brings nothing back, and events for an hour that has expired are refused. The rule is computed from the policy history, in the view `cutoffs` and in the program; a test compares the two.

## The detail record

A policy in the database cannot show that someone withdrew detail while the database was away. So there is a second record outside it. **Detail may be used only if both agree.**

It is the file `detail.json` in the directory `FLOWWATCH_DETAIL_RECORD`:

```json
{"version":1,"state":"enabled","revision":1798735491000000000,"enabled_since_ms":1798735490000,"withdrawn_at_ms":0,"token":"..."}
```

| `state` | Meaning | `revision`, `enabled_since_ms` | `withdrawn_at_ms` |
|---|---|---|---|
| `enabled` | Permits exactly this revision of the policy | That policy's | 0 |
| `prepared` | `enable` has begun. Permits nothing | Those of the coming policy | 0 |
| `withdrawn` | `disable` was asked for, and is not complete | 0 | When it was first asked for, above 0 |
| `off` | `disable` has emptied every table, the database has confirmed that its policy is off, and nobody uses detail any more | 0 | The same, or right after the last opt-in began if that is later |
| `changing` | From an older version, no longer written. Permits nothing | The last confirmed policy's, or both 0 | 0 |

**`generation`** is an extra field at the end, only in these two states. It is the SHA-256 of the whole `enabled` line with its line ending, as 64 lowercase hex digits, and so names one opt-in exactly:
- `prepared` always has it, for the `enabled` line that will follow with the same `token`.
- `withdrawn` has it if the withdrawn opt-in is known.

**The live folder** `FLOWWATCH_DETAIL_LIVE` holds the same bytes under the same name, on a temporary file system. Only the [grant service](../../services/writer/README.md#grant-service) compares the two. A permission needs both, and the service's answer.

**For every reader**, such as the API:

1. Read the file again for each use, also just before sending an answer. Never keep an earlier result.
2. Look at the names in the directory. If any matches `^withdrawn-([1-9][0-9]{12})$`, refuse, even if `detail.json` permits: a marker always counts more. Its type and contents do not matter. Refuse too if the names cannot be listed, or if any other name starts with `withdrawn-`.
3. Continue only with a whole, valid record of version 1 in the state `enabled`. Anything else means no, without contacting the database: no file, no access to it, more than 1024 bytes, not a regular file, a missing, unknown or repeated field, an empty `token`, text after it, or values that do not fit the table.
   A negative number is never valid. [`detail-record-cases.json`](detail-record-cases.json) has 32 files and whether each permits. Every reader should pass them.
4. Compare `revision` with the one from `read_policy`. If they differ, refuse.

`token` is new with every change, except from `prepared` to `enabled`. Only `enable` and `disable` use it, to notice that another command came in between, so that an older command cannot undo a withdrawal. Readers need not compare it.

Limits change only through `disable` and a new `enable`. The record does not contain them, so the writer and `maintain` remember the first ones they saw for an opt-in, and stop storing and promoting if those change.

**An opt-in never has a revision above 9223372036854775807** (2^63 - 1), so that a withdrawal always has a higher one left. This program refuses such a record. `detail-record-cases.json` still has one, as valid for the older format.

**An old `off` proves nothing.** It counts only if it is later than the start of every opt-in in the database's policy table.

Only `disable` writes `off`, after the database has answered. `maintain` never changes the file. If the file cannot be written, `disable` renames it to `withdrawn-` and the time in milliseconds. That is a marker, and means `withdrawn`. It keeps the line, so it still names the opt-in. If there is no file to rename, the marker is empty and names none.

`maintain` deletes on its own while the state is `withdrawn` or `off`, and checks on every run that no rows are left. Repeating `disable` keeps `withdrawn_at_ms` until `off`.

Revisions use all 64 bits, so do not read them as floating-point numbers.

**Where to keep it**
- On a disk that survives a restart: not a temporary file system, and **not the database's volume**, or an old copy of that volume would bring its permission along.
- Mount the directory, not the file. Every change replaces the file.
- The directory belongs to the user of `enable` and `disable`, with mode `0755`. Create it before the first use.
- Only `enable` and `disable` may write. Everything else gets it read-only. Never log its contents. The file has mode `0644` whatever the umask is, and holds no secrets or activity. Its lock file is for the owner only, and readers do not need it.
- Do not restore it from a backup.

The view `read_policy` gives the API the database's side: `enabled`, `raw_hours`, `cutoff_utc` in Unix seconds (hours that start at or before it have expired) and `revision`. It has one row, or none if there is no policy or the newest revision is not unique. A missing row permits nothing.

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
| `flowwatch_policy` | Change the policy and the gateway list; empty the other tables and count their rows, but not read them |
| `flowwatch_read_totals` | Read `live_hourly` and `live_daily` |
| `flowwatch_read_flows` | Read `live_flows`, `live_conflicts`, `live_unverified_hourly` and `read_policy` |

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
