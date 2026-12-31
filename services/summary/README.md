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
- **Problem counts** are kept per day and expire with the data. Replaying a file counts its bad rows again.
- **Counts must be plain integers.** `5.0` is refused, although the JSON Schema allows it. The collector never writes it.

## Expiry and deletion

Reads hide a window the moment it expires. `ingest` deletes expired rows every minute and overwrites their bytes in the file. The file does not shrink; the space is reused.

**When `ingest` is not running, nothing is deleted.** Run `flowwatch-history expire -db FILE` on a schedule, or delete the file.

To withdraw, stop `ingest` and delete the file and any `-journal` file next to it. Remove the Docker logs as well, because they hold the same windows. Overwriting cannot reach copies made by snapshots, backups or the disk itself.

The file is created for its owner only, and refused if others have access. Windows permissions are not checked. Keep it on a local encrypted disk, outside Git and synced folders.

## Use it from Go

The query service (#24) can import this package.

```go
store, err := summary.Open(path)
result, err := store.Read(ctx, source, from, to)
```

`Read` returns the windows that start in the range, exact totals, and gaps with the reasons `missing`, `expired` and `not_yet`. `Status` returns freshness. Another process can read while `ingest` writes. The table layout may change, so do not query the file directly.

## Checks

```sh
go mod verify
go vet ./...
go test -race -count=1 ./...
```

Tests use synthetic windows, temporary files and a simulated clock. They cover the shared contract cases, an idle day, truncated rows, replays, expiry, a full disk and killing the process while it writes.
