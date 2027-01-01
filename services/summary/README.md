# Summary history

Keeps a bounded local history of [summary v1](../../docs/summary-v1.md) windows in one SQLite file. It is off unless you start it: the collector, its image and its stdout output do not change. It opens no network port.

It stores counts per window and nothing else. Unknown keys, invalid rows and raw input are never stored or logged.

Until the site owner approves retention, use synthetic data only. See the [privacy policy](../../docs/architecture/privacy.md).

## Use it

You need Go 1.26 or later. From this directory:

```sh
go build -o flowwatch-history ./cmd/flowwatch-history
```

Choose a source alias once, and keep it. It must not be a name or address:

```sh
openssl rand -hex 16
```

From the repository root, with the collector running under Compose, start storing from now on:

```sh
docker compose logs -f --no-log-prefix --tail 0 collector | services/summary/flowwatch-history ingest -db /path/to/history.db -source ALIAS -retain 168h
```

- `-retain` is required: 1 hour to 30 days, counted from the end of each window.
- `-max-windows` limits each source to 50,000 windows unless you change it. That is 34 days at 60 seconds. The oldest are deleted first.
- Both limits belong to the file and apply to every source in it, also those that no longer send. A change takes effect at once. A longer retention only affects new data: what has expired does not come back, even if you feed the input again.
- To fill in what was missed after a reconnect, replace `--tail 0` with `--since 1h`. Repeated windows are recognized. Keep `--tail 0` when you switch history back on after turning it off, so old data does not return.
- A saved file works too: `flowwatch-history ingest ... < summaries.jsonl`.

To see totals, gaps and freshness for the last day:

```sh
services/summary/flowwatch-history report -db /path/to/history.db -source ALIAS -last 24h
```

## Behavior

| Situation | What happens |
| --- | --- |
| Invalid or truncated row | Not stored. Logged by line number and a fixed reason, and counted. |
| Same window again | Stored once, counted as `duplicate` |
| Same source and end time, different values | The first stays, the second is counted as `conflict` |
| Window past its retention, or over 5 minutes in the future | Not stored |
| Counts that contradict each other | Stored, counted as `inconsistent` |
| Idle window | Stored as zeros. This is not a gap. |
| No window for a second or more | Reported as a gap. Activity then is unknown. |
| Windows that overlap by a second or more | Stored, and reported as `overlap_seconds`. If it grows, two collectors share an alias and totals are too high. |
| Disk full or file locked | Reading goes on, so the collector is not held up. About 1,000 windows wait in memory, then the oldest are counted as `dropped`. |
| Killed or power lost | The file holds whole batches only. Feed the input again to fill in the rest. |
| Collector stopped by the same Ctrl-C | Its final short window is still stored |

- **Freshness** follows the dashboard: `stale` after two minutes or three typical windows, whichever is longer. It describes stored data, not the gateway.
- **Problem counts** are kept per minute and expire like windows. Replaying a file counts its bad rows again.
- **Counts must be plain integers.** `5.0` is refused, although the JSON Schema allows it. The collector never writes it.

## Expiry and deletion

Reads hide a window the moment it expires, also after a restart. `ingest` deletes every minute, two minutes ahead of the deadline, and overwrites the bytes in the file. The file does not shrink; the space is reused.

**When `ingest` is not running, nothing is deleted unless you schedule it.** Set up the [unattended cleanup](examples/cleanup/README.md), or delete the file when you stop. The commands behind it:

```sh
flowwatch-history expire -db FILE -lead 6h
flowwatch-history check -db FILE -margin 3h
```

`expire` deletes what expires within the lead. `check` fails if anything in the file has less than the margin left.

If the clock is ever set back past data that has already expired, every command stops with an error. Correct the clock. If it was ahead before, delete the file.

### Withdraw

1. Stop `ingest` and everything that reads the history, and turn off any scheduled cleanup.
2. Delete the file and the files that start with its name: `rm -f history.db history.db-journal history.db-wal history.db-shm`
3. Remove the Docker logs, saved summaries and your backups and snapshots, because they hold the same windows. Overwriting cannot reach those copies, or old blocks inside an SSD.

| File | Holds |
| --- | --- |
| `history.db` | The history |
| `history.db-journal` | Old pages while a write is running, so it can contain windows. Empty afterwards. After a crash it stays until the next start, which needs it to repair the history. |
| `history.db-wal`, `history.db-shm` | Never created by this program. Another SQLite tool can leave them. |

The program writes no other files. SQLite keeps its temporary data in memory.

The file is created for its owner only, and refused if others have access. Windows permissions are not checked. Keep it on a local encrypted disk, outside Git and synced folders.

### After restoring an older copy

An older copy can hold windows that were deleted since, and a longer retention than the one that deleted them. Nothing in the copy shows this. Before anything else uses it, remove them:

```sh
flowwatch-history withdraw -db FILE -until TIME
```

This deletes every window of every source that ended at or before `TIME`, and a replay cannot bring them back. Later windows and the retention stay as they are.

- **It cannot tell whether `FILE` is a fresh copy, or whether `TIME` is right.** Whoever restores must guarantee both. Work out `TIME` from every limit that applied since the copy was made.
- **Limits count until they were replaced.** Three days that were extended to 30 at noon on the 10th give noon on the 7th. Use the latest time of all limits and withdrawals, also of those that failed.
- It refuses a missing file and a `TIME` in the future. An earlier `TIME` than before changes nothing.
- If another program is writing, it waits up to five seconds at each step, then refuses. It does not notice a program that is idle.
- Before it reports success, it reads back the mark and checks that no window or problem count is left up to it. It refuses a copy that fails this check, also for an earlier `TIME`.
- **A run that was killed or cut off leaves either the original or the finished copy,** and nothing tells you which. After that, and after any error, never use that copy again.
- **Give every attempt its own new, private directory,** with nothing else in it. To discard a copy, first stop everything that uses it, and check that it has stopped. Then delete only that file, which this attempt created, and by their exact names its `-journal`, `-wal` and `-shm` files. Never delete by wildcard or by the start of a name, because a backup can share it.
- Keep the source backup, other attempts and any record of used attempts. If you are not sure that a copy belongs to this attempt, delete nothing: set it aside and do not use it again.

No other FlowWatch program runs this command. Until recovery is approved, use it on synthetic files only.

## Use it from Go

The query service (#24) can import this package.

```go
store, err := summary.Open(path)
result, err := store.Read(ctx, source, from, to)
```

`Read` returns the windows that start in the range, exact totals, and gaps with the reasons `missing`, `expired` and `not_yet`. `Status` returns freshness. Another process can read while `ingest` writes. The table layout may change, so do not query the file directly.

## Dependency

The only direct dependency is [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite) v1.64.0, SQLite translated to Go. It needs no C compiler. It is used by this module only, not by the collector.

- **License:** BSD 3-Clause. SQLite itself is in the public domain. The indirect modules in `go.mod` use BSD 3-Clause or MIT licenses.
- **Verification:** `go.mod` pins every version and `go.sum` their hashes. Go checks new hashes against the public checksum database. `go mod verify` checks the downloaded copies again.
- **Updates:** change the version with `go get modernc.org/sqlite@VERSION`, then run `go mod tidy` and the checks below. Keep the `modernc.org/libc` version that SQLite asks for.

## Checks

```sh
go mod verify
go vet ./...
go test -race -count=1 ./...
```

Tests use synthetic windows, temporary files and a simulated clock. They cover the shared contract cases, an idle day, truncated rows, replays, expiry, policy changes, a full disk, killing the process while it writes, and the cleanup example including failure and recovery. systemd itself is not part of the tests.
