# flowwatch-store

Stores [flow v1](../../contracts/flow-v1/README.md) events in [ClickHouse](../../storage/clickhouse/README.md), deletes them on time and keeps hourly and daily totals.

It is not connected to anything yet. The collector does not produce flow v1, and no image or Compose service includes this program.

## Off by default

`write` stores nothing unless all of these hold:

1. `FLOWWATCH_FLOW_OUTPUT=on` and `FLOWWATCH_DETAIL_STORAGE=on`. Otherwise it exits without contacting the database.
2. Someone ran `enable` with all three limits.
3. `maintain` finished a run in the last 5 minutes.

The last two are checked again before every batch.

## Use

Connection settings are `FLOWWATCH_CLICKHOUSE_URL`, `FLOWWATCH_CLICKHOUSE_USER` and `FLOWWATCH_CLICKHOUSE_PASSWORD_FILE`. The URL must use `https` unless it is loopback. Run each command as a user with the [matching role](../../storage/clickhouse/README.md#accounts).

| Command | Role | What it does |
|---|---|---|
| `migrate` | administrator | Creates or updates the schema. Safe to repeat |
| `enable -raw-hours 24 -hourly-days 30 -daily-days 30` | policy | Turns storage on, or changes the limits |
| `gateway -verify ID` or `-remove ID` | policy | Says whether an exporter is a [shared gateway](../../storage/clickhouse/README.md#exporters). Without this it gets no stored totals |
| `maintain` | maintenance | Deletes expired data and updates totals every 10 seconds. Run exactly one |
| `write` | writer | Stores flow v1 JSON Lines from standard input |
| `reconcile` | maintenance | Compares totals between tiers; exits 1 if they differ. Stop the writer and run `maintain -once` first |
| `disable` | policy | Hides all data at once, then deletes it. Repeat it if it fails |
| `size` | none | [Estimates disk space](../../storage/clickhouse/README.md#sizing) |

Turning storage on starts empty and refuses anything observed earlier, so old data cannot be replayed. Keep `maintain` running after `disable`: it also deletes a batch that was still on its way.

## When things go wrong

- **Database slow, full or down:** the writer retries with growing pauses of up to 10 seconds, until the [deadline](#deadlines) of each event. Retries are safe to repeat.
- **Queue full:** after 50,000 events, new ones are dropped. `-block` slows the input down instead, until the event that waits for room reaches its deadline.
- **Database refuses a batch** for another reason: the writer counts it and exits.
- **Writer stopped or crashed:** queued events are lost. Nothing is written to disk. A normal stop allows 5 seconds to finish.
- **Late events:** accepted until 10 minutes before their hour expires, unless they [may repeat an expired event](../../storage/clickhouse/README.md#conflicts-across-hours).
- **Observation or export time** more than 5 minutes ahead, or observation, export or receipt before storage was turned on: refused.
- **Receipt time** more than 1 second ahead (`rejected_receipt_in_future`), or already 60 seconds ago (`rejected_receipt_too_old`): refused.
- **Clock differs from the database by more than 20 seconds:** maintenance refuses to run, so the writer stops too.

The writer prints its totals to standard error every minute and at exit, with fixed names and never any input. At exit, `received` equals the sum of `written`, `unconfirmed`, `capabilities_skipped`, `rejected_*` and `dropped_*`. `maintain` reports `rows_expired_before_rollup` if events expired before they were counted.

## Deadlines

| Deadline | Counted from | Enforced |
|---|---|---|
| 60 seconds in memory | The original `received_utc`, so time in the collector's queue counts too. A receipt up to 1 second ahead counts as now | On arrival, while waiting for room with `-block`, once a second in the queue, before every try, and during pauses and requests, which end at the earliest deadline in the batch |
| Retention | The start of the observation hour, under every limit that applied since. The writer stops 10 minutes earlier | Before every try, with the policy read again each time. A retry carries the expiry of the current policy |

An event exactly at its deadline is refused. No retry, delay or reconnect extends either deadline. The time left is worked out once, on arrival, and then measured by the monotonic clock, so setting the host's clock back extends neither. The collector stops sending after 55 seconds, which nominally leaves 5 for the writer. Time in a pipe or socket buffer takes from that. Its own retention check counts from the observation itself, so with the same limit the writer's is stricter.

A file of old records is refused, because its receipt times are too old.

## What the counts mean

| Count | Meaning |
|---|---|
| `written` | The database confirmed the row |
| `unconfirmed` | At least one try ended without a definite answer, such as a lost reply or a request cut off at the deadline, and no later try was confirmed. The row may or may not be stored |
| `dropped_*`, `rejected_*` | Certainly not stored |

Each event ends in exactly one of them. When in doubt, the writer says `unconfirmed`. A retry after a lost reply cannot count twice, because the replay key stays the same.

`written` does not mean that the event was new. Only `maintain` can tell, and reports `events_admitted`, `events_repeated`, `events_conflicting`, `events_expired_before_check` and `events_refused_as_possible_replay`.

## Check

```bash
go vet ./... && go test -race -count=1 ./...
```

With Docker, this also tests against disposable ClickHouse containers on loopback. It takes about 90 seconds. The image is pinned by digest:

```bash
FLOWWATCH_INTEGRATION=1 go test -count=1 -v ./...
```

Add `FLOWWATCH_MEASURE=1` for row size and speed.

## Results

Measured on 2026-12-31 with ClickHouse 25.8.33.6 on a shared 4-CPU cloud machine. All data is synthetic.

| Check | Result |
|---|---|
| Contract fixtures | All 11 valid lines and every rejected case handled as the contract says; 6 distinct flows stored from 7 |
| Accuracy | 20,000 random flows with repeats match an independent sum in both tiers, beyond 64 bits and for each sampling state |
| Replay, late arrival, restart | Totals unchanged by a full replay, new maintenance process and forced merges; a late event counts once; conflicts are listed and excluded |
| Reconciliation | Tiers agree; a deliberately wrong total is found |
| Expiry | Events present 6 minutes before their deadline and deleted 4 minutes before; totals outlive them; a straggler does not damage them |
| Conflict across hours | The first delivery still counts alone after its hour is deleted, with maintenance restarted every 20 seconds through the last 9 minutes. A repeat arriving later is refused |
| Maintenance down through an expiry | The TTL deletes the first delivery's hour. Events, hourly and daily totals stay right before and after maintenance returns, whether the conflict came before or during the outage |
| Check interrupted | Same result after stopping behind each step, with more deliveries arriving before the next run |
| Deadlines in the writer | Exact limits for the receipt time. An event leaves on time from the queue, batch wait, policy check, request and pause, while a younger one in the same batch is stored. A shorter policy applies between two tries |
| Host clock set back 30 minutes | Neither deadline gets longer, also with a full queue and `-block` |
| Reply lost after the insert | One stored event and one outcome: `written` if a retry is confirmed, otherwise `unconfirmed`, also after opt-out or a stop |
| Unverified exporters | Never in a stored total and not readable by the totals role. Verifying and taking it back moves the totals; nothing is left after 24 hours |
| Changing limits | Without any maintenance run, 24 → 2 → 24 hours hides a three-hour-old event at once and for good, and 30 → 3 → 30 days does the same to totals. New events for the expired hour are refused |
| Deadlines | The database and the program agree for 10 random policy histories and every hour or day in range |
| Expiry by the database alone | TTL deletes the row without maintenance |
| Withdrawal | Reads stop, a batch landing afterwards is deleted, and old events are refused after turning storage on again |
| Files | Gone from disk about 60 seconds after deletion |
| Database killed during writing | All 20,000 events stored and counted once after a restart |
| Disk full | Events refused, retried and counted as dropped; totals and deletion still work; writing resumes when space returns |
| Migrations | Same schema and grants after stopping behind each of 59 statements and running again |
| Access | Each role is denied everything outside its job |
| Logs | A marker address is in no log or text file, even after a failing query that names it |
| Size and speed | 57 bytes per event; about 12,000 events per second for one writer; 2.4 seconds to check and total 500,000 events, 22 to 28 seconds for 4 million |

## Not tested

- Waiting out a real 24 hours or 30 days. Tests move the program's clock. The views use the database's real clock, and are tested with older data and shorter limits. The TTL test uses a deadline seconds away.
- Power loss, damaged files, TLS, replicas, several writers and long runs at high rates.
- Real records, which may be larger or compress differently.

## Known limits

- The monotonic clock stands still while the host is suspended. Events in memory then stay for that time too.
- "First" is the first delivery that maintenance checked. Within one maintenance run it follows the writer's clock, so if that was set back between two starts, a later conflicting delivery can win.
