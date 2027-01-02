# flowwatch-store

Stores [flow v1](../../contracts/flow-v1/README.md) events in [ClickHouse](../../storage/clickhouse/README.md), deletes them on time and keeps hourly and daily totals.

It is not connected to anything yet. The collector does not produce flow v1, and no image or Compose service includes this program.

## Off by default

`write` stores nothing unless all of these hold:

1. `FLOWWATCH_FLOW_OUTPUT=on` and `FLOWWATCH_DETAIL_STORAGE=on`. Otherwise it exits without contacting the database.
2. Someone ran `enable` with all three limits.
3. The [detail record](../../storage/clickhouse/README.md#the-detail-record) permits exactly the policy that the database has.
4. `maintain` finished a run in the last 5 minutes, and after this opt-in.
5. The [grant service](#grant-service) confirms this opt-in.

The last four are checked again before every batch.

**Disposable labs only.** The grant service, its roles and keys are approved for synthetic tests. There is no set-up for anything else.

## Use

Connection settings are `FLOWWATCH_CLICKHOUSE_URL`, `FLOWWATCH_CLICKHOUSE_USER` and `FLOWWATCH_CLICKHOUSE_PASSWORD_FILE`. The URL must use `https` unless it is loopback. Run each command as a user with the [matching role](../../storage/clickhouse/README.md#accounts).

`FLOWWATCH_DETAIL_RECORD` is the absolute path of the directory with the [detail record](../../storage/clickhouse/README.md#the-detail-record). `enable` and `disable` must be able to write there, `write`, `maintain` and `grant-service` only read. Without it, `enable` and `write` refuse, and `disable` still deletes but fails.

`FLOWWATCH_DETAIL_LIVE` is the live folder, on a temporary file system (tmpfs). Only `enable`, `disable` and `grant-service` get it. `write` and `maintain` never do.

`FLOWWATCH_GRANT_ADDRESS` is where the grant service listens (default `:9443`) and where the others ask it (default `grant:9443`). Each finds its keys in its own folder in `/run`, or in `FLOWWATCH_GRANT_KEYS`.

| Command | Role | What it does |
|---|---|---|
| `migrate` | administrator | Creates or updates the schema. Safe to repeat |
| `grant-service` | none | [Says whether detail may be used right now](#grant-service). Run exactly one |
| `enable -raw-hours 24 -hourly-days 30 -daily-days 30` | policy | [Turns storage on](#turning-on-and-changing-limits), from off and empty |
| `gateway -verify ID` or `-remove ID` | policy | Says whether an exporter is a [shared gateway](../../storage/clickhouse/README.md#exporters). Without this it gets no stored totals |
| `maintain` | maintenance | Deletes expired data and updates totals every 10 seconds. Run exactly one, also while you run `enable`: without [its proofs](#proof-of-expiry), nothing can be turned on. `-once` gives none |
| `write` | writer | Stores flow v1 JSON Lines from standard input, or from the collector with [`-socket PATH`](#socket) |
| `reconcile` | maintenance | Compares totals between tiers; exits 1 if they differ. Stop the writer and run `maintain -once` first |
| `disable` | policy | Blocks all use at once, [also while the database is away](#withdrawal-during-an-outage), then deletes the data. Repeat it if it fails |
| `disable-durable` | policy | The same without live folder and keys, if those are gone. It always ends with an error, because it cannot confirm that nobody uses detail any more |
| `size` | none | [Estimates disk space](../../storage/clickhouse/README.md#sizing) |

Turning storage on starts empty and refuses anything observed earlier, so old data cannot be replayed. Keep `maintain` running after `disable`: it also deletes a batch that was still on its way.

**The first minute is discarded.** After every start, `write` waits for a maintenance run that is later than all it finds, also if those lie in the future. From then on it still reads and drops everything for 60 seconds, and counts all of that in `dropped_at_start`. If that run comes late, the 60 seconds also begin late. So nothing from before the opt-in waits in the socket, and a run from before it never counts, also if the clock was set back. In that case, nothing is stored until the clock has passed the old run. Waiting has no time limit while the checks succeed. But once such a run was seen, the writer ends when the newest one is 5 minutes old.

## Grant service

`grant-service` is the only program that may say "detail is allowed now". It reads the record and the live folder again for every question, and answers only if it has seen this opt-in from the beginning: first off and empty, then the preparation, then the grant. The [contract with all cases](testdata/grant/README.md) has the details.

- **Who may ask what:** five roles, each with its own issuer, name and folder of keys. A key of one role gets no answer to the questions of another.
- **Limits:** 16 connections in all. A question takes at most 1 second in all.
- **During an opt-in,** it also passes [two proofs](#proof-of-expiry) from `maintain` to `enable`, and accepts no grant without both.
- **The API's answers** must be completed within 45 seconds. Otherwise the service keeps the admission lock until it exits, and no drain can succeed before.
- **If the service is not there,** nothing is stored, promoted or shown. Expiry and deletion go on.
- **If it dies during an opt-in,** nothing replaces it for that opt-in. `disable` still blocks and deletes, but never confirms that nobody uses detail any more. In a disposable lab: throw the lab away.

**Keys** are only for tests, which make them, keep them in memory and delete them. Tests that need files use `/dev/shm`, and a second process deletes those even after a hard kill.

## Withdrawal during an outage

`disable` first records the withdrawal outside the database. If it then fails, detail is already blocked and stays blocked, through any restart of the database and the programs:

1. The writer drops what it holds and exits within a few seconds.
2. Once the database is back, `maintain` deletes everything, without waiting for anyone. Until then it prints an error on every run. It reports `"detail_record":"withdrawn"`, and `"withdrawal_overdue":true` if anything was still stored 24 hours after the withdrawal, also if this run deleted it.
3. Run `disable` again until it exits with 0. That turns the policy in the database off too, and ends the withdrawal.

**In order, `disable`:**
1. marks the live folder, which needs no lock, and then the record
2. waits for the exclusive admission lock and asks the grant service, [within 60 seconds in all](testdata/grant/README.md#enable-and-disable), and deletes meanwhile
3. writes `off` only if all three steps below are confirmed

**`disable` prints a report**, also when it fails:

| Field | Meaning |
|---|---|
| `request_recorded` | The withdrawal is in the record and survives a restart |
| `access_fenced` | No API answer holds detail any more, and no new one can begin |
| `purge_verified` | Every table is empty, the policy is off, and nothing can arrive late |
| `requested_at`, `delete_by` | When the withdrawal was first asked for, as known from the record, the live folder or the operator, and 24 hours later. Trying again never makes it later |
| `blocked_by` | `detail record`: holds through outages and restarts. `live folder`: only until a restart. `database`: only this database blocks, so an old copy of it would not. `NOTHING`: detail can be used |
| `deletion_confirmed` | The same as `purge_verified` |
| `deadline` | What became of `delete_by`, judged after the deletion: `open`, `met`, or `missed` if data was still there later. `unproven` if it was too late to tell when the data went, or if the record of an earlier withdrawal may be lost, such as with an empty live folder while detail was on |

`deadline` is only about those 24 hours. Every event and total also has its own earlier or later limit, which `maintain` enforces. The report says nothing about that one: if `maintain` was stopped as well, data may have stayed beyond its own limit although `deadline` is `met`.

**If the record cannot be written**, for example on a full disk, `disable` renames it to `withdrawn-` and the time. That blocks in the same way and keeps the time, so `maintain` still deletes. If renaming fails too, it removes the record. That blocks, but loses the time.

**If nothing works and the database is away**, for example on a read-only disk, the old permission stays and **nothing blocks**. `disable` reports `"blocked_by":"NOTHING"` and `DETAIL IS NOT BLOCKED`. No program can repair this alone:

1. Stop the API and the writer. **Do not start them with detail**, because they would use the old permission as soon as the database is back.
2. Note `requested_at` from the report.
3. Repair the disk, start the database, and run `disable -requested-at TIME` with that time. Repeat it until it exits with 0 and reports `"deletion_confirmed":true`.
4. Only then start the programs with detail again. They refuse until someone runs `enable`.

Until step 3 succeeds, data expires by its normal limits only, so the 24 hours can be missed.

## Turning on and changing limits

Only `enable` permits detail, and it never decides to delete. It needs a complete withdrawal first: the record is `off` and newer than every opt-in in the database, the live folder and all tables are empty, and no answer holds the admission lock.

**To change a limit, run `disable` and then `enable`. That deletes everything.** Limits cannot change while storage is on. If somebody changes them in the database anyway, the writer ends, nothing more is promoted, and the shorter limits count.

Until `maintain` has given both proofs, `enable` waits. So it normally takes a few seconds, up to about 15 if an ordinary run comes first, and at most 150 in all.

If `enable` fails, it says which of these holds:

| Message | Meaning |
|---|---|
| Anything else | Refused. Nothing was changed |
| `not confirmed` | Nothing is permitted. Run `disable` before the next try |
| `may be active` | Detail may be in use. Run `disable` now |

**An existing store from before the grant service** has a record without a matching live folder. `disable` blocks and deletes it, but cannot confirm the drain.

**A new lab** has no record yet. Its test harness runs `disable -fresh-lab` once, after it has made the folders and the database itself. That flag and empty folders prove nothing by themselves: a restored, empty target looks the same. So never use it to repair a failed withdrawal or recovery.

`gateway -remove` is not covered: if it fails, the totals of that exporter stay readable until it is repeated.

At the highest possible revision, `gateway` refuses to verify, and reports a removal as not confirmed. `maintain` still removes the totals.

## Proof of expiry

Only for disposable labs with synthetic data. `enable` may turn storage on only while `maintain` can show that it deletes. The [contract with all cases](testdata/grant/PROOF.md) has the details.

| Step | What happens | If it fails |
|---|---|---|
| 4 | The service confirms the preparation. The 150 seconds for everything begin | `not confirmed` |
| 4a | **Phase off:** `enable` gets a challenge. `maintain` empties all tables, tries its right to drop partitions, and finds 0 rows | Begins again after 1 second |
| 5 | `enable` sends the policy. It repeats that only if the database clearly says that it is busy and has not started it. The database accepts it only within 30 seconds of its own time in 4a. `enable` reads it back | `not confirmed` |
| 5a | **Phase on:** a new challenge for exactly that row. `maintain` tries its rights again and deletes all that is due | Begins again, within the 30 seconds since phase off |
| 6, 7 | `enable` publishes the grant in both folders, within 30 seconds of phase on | `not confirmed`, or `may be active` once it has written |
| 8 | The service confirms the grant. It accepts one only if it sees it in time | `may be active` |

- **Each challenge works once,** for one service process, database, preparation, phase and policy, and for less than 30 seconds from its issue. All clocks go on while the host sleeps.
- **After a lost reply** in 4a, the first challenge may have been used. So its time keeps counting, in `enable` and in the database's condition, however often 4a begins again. A clear refusal does not count.
- **If the service cannot read its clock,** it refuses, also in step 4. A start that it has already noted stays.
- **A restart of the service** ends everything. Only `disable` leads on, and there is no second try by itself.
- **`maintain` answers only** if its last ordinary run had no error, it holds the lock, and the database says that none of its old sessions is left. It looks every second between two runs, and a proof delays a run by at most 30 seconds.
- **A late policy** is possible: a statement that started in time can still write its row later. It permits nothing, and `disable` waits for it.

**A proof is not evidence of deletion.** The service compares what the two roles say, and believes them. It cannot notice a `maintain` that lies, rights that are lost after the proof, or rows that somebody else has removed. The first full run after the opt-in is still needed before `write` stores anything, and the tests of expiry and restore stay as they are.

## Late statements

A program can be paused just before it sends a statement, and go on after a withdrawal and a new opt-in. So that old rows never come back and new ones are never lost:

- **Every INSERT** carries the policy: its revision, start and limits must still be the newest. Otherwise it stores nothing.
- **Every other change,** such as emptying, moving or dropping a partition, runs in a database session. Its name comes from the newest opt-in, so a later one can ask for it. The program opens the session, checks that the change is still right, and then sends it. Waiting for a fixed time instead would not be enough, because an accepted request can take any time.
- **A new opt-in first asks for all old sessions,** each account for its own: `enable` before it turns the policy on, `maintain` before its first promotion and after every restart. An unused session is closed, and its late statement refused. Only if the database then says that it is gone, the opt-in goes on. **If one is still in use, nothing new is stored:** this attempt ends at once. `maintain` completes no run and tries again at its next one. `enable` fails: run `disable`, then `enable` again. Every attempt checks everything from the start.
- **Expiry and every purge** have sessions of their own, so an old promotion does not stop them. If one of them is itself held, the run fails and says so.
- **At most 100 opt-ins,** because all of their names are asked for, within 5 seconds together. Maintenance can still check 100, but `enable` refuses one more. After that, make a new lab.
- **What is already running** holds one of three fixed query IDs. `disable` waits until all three are free, deletes, and does both again.

## When things go wrong

- **Database slow, full or down:** the writer retries with growing pauses of up to 10 seconds, until the [deadline](#deadlines) of each event. Retries are safe to repeat.
- **Queue full:** after 50,000 events, new ones are dropped. `-block` slows standard input down instead, until the event that waits for room reaches its deadline.
- **Grant service away:** the writer keeps asking and sends nothing. Each event is dropped at its [deadline](#deadlines). `maintain` still deletes what is due, then reports `promotion_refused` and fails, so the writer stops after 5 minutes.
- **Rows that cannot be promoted or counted** go 5 minutes before their deadline like all others, and are counted in `rows_expired_before_rollup` or `events_expired_before_check`.
- **Promotion stopped halfway, and the first of its rows are due:** the staging table can only be emptied as a whole, so newer rows in it go too. `rows_discarded_before_expiry` counts them. **This is loss,** except for rows that were already copied. `rows_with_uncertain_deletion` counts rows whose deletion gave no clear answer.
- **Storage disabled, or maintenance stale:** the writer checks every 3 seconds, also without input, drops what it holds and exits. If it cannot reach the database, it exits once the last known maintenance run is 5 minutes old.
- **Database refuses a batch** for another reason: the writer counts it and exits.
- **Writer stopped or crashed:** queued events are lost. Nothing is written to disk. A normal stop allows 5 seconds to finish.
- **Late events:** accepted until 10 minutes before their hour expires, unless they [may repeat an expired event](../../storage/clickhouse/README.md#conflicts-across-hours).
- **Observation or export time** more than 5 minutes ahead, or observation, export or receipt before storage was turned on: refused.
- **Receipt time** more than 1 second ahead (`rejected_receipt_in_future`), or already 60 seconds ago (`rejected_receipt_too_old`): refused.
- **Clock differs from the database by more than 20 seconds:** maintenance refuses to run, so the writer stops too.

The writer prints its totals to standard error every minute and at exit, with fixed names and never any input. At exit, `received` equals the sum of `written`, `unconfirmed`, `capabilities_skipped`, `rejected_*` and `dropped_*`. `maintain` reports `rows_expired_before_rollup` if events expired before they were counted.

## Socket

`write -socket PATH` creates a Unix socket for the [collector's flow records](../../collector/README.md#optional-flow-records) and reads it instead of standard input. Linux only. There is no network option and no fallback: if the socket cannot be created, the program exits.

**Set-up**
- Create the directory first: owned by the writer's user, mode `0750`, without symbolic links in its path. Its parent directories must not be writable by others.
- Give the directory a group made only for this, and add both users to it. The socket gets that group and mode `0660`, and is checked before anyone can connect.
- **Use one collector per socket, and trust every program in the group.** The writer cannot tell who connects. In a test, another program kept its connection open for 9 seconds while the collector sent 100 rows per second: one collector connection was refused and 425 rows were lost. `refused_connections` shows that this happened, but the collector does not know it.

Both switches, the policy and recent maintenance are checked before the socket appears. A lock file next to it, `PATH.lock`, keeps a second writer out and stays there. A socket left by a crash is replaced. Anything else at that path is left alone, and the program exits.

**Health checks:** the socket file alone proves nothing, because a killed writer leaves it behind. Check that the process is running too. Do not connect to test it: that takes the place of a waiting collector and counts as a connection.

**Connections** are read one at a time, in the order in which they were made.
- If the writer was paused, the collector may have reconnected several times. What it sent on connections it has since closed is still read.
- Besides the open connection whose turn it is, one more may wait for up to 5 seconds. Any other is closed unread and counted in `refused_connections`.
- At most 32 accepted connections and 33 in the kernel wait. Beyond that, connecting fails, and the sender keeps its rows.
- Only a line ending completes a row. The collector sends an unfinished one again, so the first part is dropped and counted in `unfinished_rows`, not in `received`. A connection that stops inside a row is closed after 5 seconds.

**Stopping** removes the socket first. A normal stop then reads what the collector has already closed, for up to a second. When storage is disabled, everything unread and queued is dropped. Nothing is kept for the next start, and rows received before storage was enabled again are refused.

**What was lost?** There is no acknowledgement. The collector's `sent` means that the kernel took a row, and the writer's `received` that it read one. Their difference is the loss in between, but only if all of this is true. Otherwise the loss is **unknown**, not zero:
- One collector ran, and both programs printed their final counts.
- The collector stopped first, and the writer then read every connection to its end.

After a crash of the writer, its queue and the rows in the socket's buffers are gone and nobody counted them.

## Deadlines

| Deadline | Counted from | Enforced |
|---|---|---|
| 60 seconds in memory | The original `received_utc`, so time in the collector's queue counts too. A receipt up to 1 second ahead counts as now | On arrival, while waiting for room with `-block`, once a second in the queue, before every try, and during pauses and requests, which end at the earliest deadline in the batch |
| Retention | The start of the observation hour, under every limit that applied since. The writer stops 10 minutes earlier | Before every try, with the policy read again each time. A retry carries the expiry of the current policy |

An event exactly at its deadline is refused. No retry, delay or reconnect extends either deadline. The time left is worked out once, on arrival, and then measured by the monotonic clock, so setting the host's clock back extends neither. The collector stops sending after 55 seconds, which nominally leaves 5 for the writer. Time in a pipe or socket buffer takes from that. Its own retention check counts from the observation itself, so with the same limit the writer's is stricter.

A file of old records is refused, because its receipt times are too old.

**Input buffer:** the bytes of a row are cleared as soon as it is parsed, and those of an unfinished row after 5 seconds or on a stop, also while nothing else arrives. On standard input, such a row counts as invalid once it ends. Rows that nobody has read yet wait in the kernel's pipe or socket buffer, where this program cannot clear them. Their deadlines are checked when they are read.

## What the counts mean

| Count | Meaning |
|---|---|
| `written` | The database confirmed the row |
| `unconfirmed` | At least one try ended without a definite answer, such as a lost reply or a request cut off at the deadline, and no later try was confirmed. The row may or may not be stored |
| `dropped_*`, `rejected_*` | Certainly not stored |

Each event ends in exactly one of them. `connections`, `refused_connections` and `unfinished_rows` are not part of that sum. When in doubt, the writer says `unconfirmed`. A retry after a lost reply cannot count twice, because the replay key stays the same.

`written` does not mean that the event was new. Only `maintain` can tell, and reports `events_admitted`, `events_repeated`, `events_conflicting`, `events_expired_before_check` and `events_refused_as_possible_replay`.

## Check

```bash
go vet ./... && go test -race -count=1 ./...
```

With Docker, this also tests against disposable ClickHouse containers on loopback. It takes about 10 minutes. The image is pinned by digest:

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
| Deadlines in the writer | Exact limits for the receipt time. An event leaves on time from the queue, batch wait, policy check, request and pause, while a younger one in the same batch is stored. Limits that change between two tries end the writer |
| Host clock set back 30 minutes | Neither deadline gets longer, also with a full queue and `-block` |
| Input split anywhere | Same rows for a cut at every byte. On a connection, a row cut at any byte and sent again is received once |
| Input buffer | Marked bytes of valid, invalid, oversized and unfinished rows are gone while the reader waits; the start of the next row is kept |
| Reconnects | 20,000 rows over at least 3 connections, with the program paused for 7 seconds: each stored once, none refused |
| Waiting connections | Bounded at 32 and 33. Extra open ones are closed without disturbing the one being read |
| Program killed while reading | The next start replaces the socket; nothing is stored twice |
| Storage disabled or maintenance stale | Without traffic, the socket is gone within 10 seconds. Under load, nothing old is stored after enabling again |
| Socket access | Wrong modes, owners, links, files, live sockets and a second writer are refused. Users outside the group cannot connect, and those in it cannot replace the socket |
| Database closes idle connections | The writer opens a new connection for every request, so it never sends one on a connection that the database is closing. Writes around ClickHouse's 10-second limit all succeed. Reusing connections, as before, loses some replies |
| Reply lost after the insert | One stored event and one outcome: `written` if a retry is confirmed, otherwise `unconfirmed`, also after opt-out or a stop |
| Unverified exporters | Never in a stored total and not readable by the totals role. Verifying and taking it back moves the totals; nothing is left after 24 hours |
| Changing limits | Without any maintenance run, 24 → 2 → 24 hours hides a three-hour-old event at once and for good, and 30 → 3 → 30 days does the same to totals. New events for the expired hour are refused |
| Deadlines | The database and the program agree for 10 random policy histories and every hour or day in range |
| Expiry by the database alone | TTL deletes the row without maintenance |
| Withdrawal during an outage | With the database stopped, `disable` fails and blocks. After the database and the programs return, the writer refuses, maintenance deletes everything, and only `enable` permits again, from empty. Before this change, both the old and a new event were readable |
| Record cannot be written | The old permission is gone and the time of the withdrawal is kept, on a full disk too. On a read-only one the report says that nothing blocks |
| `enable` without proof | With a missing, damaged, unreadable or mismatched record, or an old copy of the database, it refuses and the stored data is unchanged |
| Detail record | A missing, damaged, repeated-field, linked or contradicting record, or one for another policy, permits nothing. An old copy of the database stays blocked. A withdrawal during `enable` wins |
| Withdrawal | Reads stop, a batch landing afterwards is deleted, and old events are refused after turning storage on again |
| Grant service | All 45 service cases play against the real program, and one wrong answer fails them. 41 client and 18 service identities, for every role. 16 connections in all |
| Lost API answers | 10,000 in a row leave one descriptor, no task, and never a free lock. An answer held for 90 (scaled) seconds counts as lost after 45, and its late completion changes nothing |
| Interrupted opt-in | Stopped at every step, `disable` always wins and never confirms a drain that it cannot prove |
| Proof of expiry, service | All 158 scenarios of the contract and 27 more over real connections, with a clock that the test moves. Each of its 30 rules is left out in a second build: all 104 controls then fail at the step that they name |
| Proof of expiry, opt-in | All 30 cases of `enable`, 12 times of the database, 51 sweeps, 9 late policies and 8 cases about independence, with a real database. The real programs turn storage on together |
| Proof of expiry, time | Both sweeps and the policy take about 0.5 seconds, or 2 with four heavy queries beside them. With the waits of 1 second, the first challenge until the second proof took 2.5 to 4.3 of the 30 seconds |
| Late statements | Each of 7 inserts, held back or caught while it runs, stores nothing after a withdrawal and a new opt-in. Without its rule, it does |
| Requests that hold their session | The database has accepted an old purge, emptying, move, partition or totals deletion, but not its last byte. The new opt-in takes no row until it has ended, and expiry goes on, also right after the withdrawal and after a restart. Without asking for the session, new rows are lost |
| Two old programs with the same session name | The second cannot revive the statement of the first |
| Session answers | Only code 372 counts as proof. A 200 with a missing, other or cut body, a session that is in use or does not close, no answer, or more than 100 opt-ins stop the attempt |
| Clock set back before an opt-in | A run from before it that looks later opens the writer only if the rule is left out. Neither does a new run in the same millisecond |
| Two `maintain` processes | Only one gets the lock, and it is free again after a kill. If a statement of the killed one is still open, the second promotes nothing. With the lock alone, rows of a new opt-in are lost |
| Early expiry | Each of the 6 tables with a deadline is empty 4 minutes before it and not yet 6 minutes before, also without the grant service and for rows that were never counted |
| Withdrawal under load | 15 seconds of repeated opt-ins with writer and maintenance running: nothing is left, right away or later |
| Keys for tests | Gone after success, failure, an interrupt and a hard kill |
| Files | Gone from disk about 60 seconds after deletion |
| Database killed during writing | All 20,000 events stored and counted once after a restart |
| Disk full | Events refused, retried and counted as dropped; totals and deletion still work; writing resumes when space returns |
| Migrations | Same schema and grants after stopping behind each of 63 statements and running again |
| Access | Each role is denied everything outside its job |
| Logs | A marker address is in no log or text file, even after a failing query that names it |
| Size and speed | 57 bytes per event; about 12,000 events per second for one writer; 2.4 seconds to check and total 500,000 events, 22 to 28 seconds for 4 million |

## Not tested

- Waiting out a real 24 hours or 30 days. Tests move the program's clock. The views use the database's real clock, and are tested with older data and shorter limits. The TTL test uses a deadline seconds away.
- Power loss, damaged files, TLS to the database, replicas, several writers and long runs at high rates.
- Real records, which may be larger or compress differently.

- The grant service with the API, in containers, and with real tmpfs volumes of 64 KB.

## Known limits

- **A copied or restored environment** has its own record and grant service. Nothing here can tell it from the original.
- **If the grant service ends during an opt-in,** or an API answer is lost, no later drain can be confirmed. That lab needs to be replaced. The same holds for an old `off` record.
- **A statement that was permitted just before** the service ended can still run. The purge deals with it.
- **Only one `maintain` promotes.** It locks the folder of the record, which it can only read. A second one deletes what is due and reports an error. This works if both see the same folder on the same host. The lock alone permits nothing: a killed process can leave a request in the database, so the next one asks for it first.
- `enable` cannot read the time of the last maintenance run. If the clock was set back, a run may lie in the future. Then nothing is stored until the clock has passed it.

- The monotonic clock stands still while the host is suspended. Events in memory then stay for that time too.
- "First" is the first delivery that maintenance checked. Within one maintenance run it follows the writer's clock, so if that was set back between two starts, a later conflicting delivery can win.
