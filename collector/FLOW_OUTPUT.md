# Optional flow output

The collector can send [flow v1](../contracts/flow-v1/README.md) rows to a private local sink. This is **off by default** and nothing else changes when it is on: stdout still carries only summary v1. Rows identify devices and their activity. Under the [privacy policy](../docs/architecture/privacy.md), use synthetic data only until the owner has approved live detail. The Compose file does not enable or pass through any of these settings.

| Variable | Value |
| --- | --- |
| `FLOWWATCH_FLOW_OUTPUT`, `FLOWWATCH_DETAIL_STORAGE` | Both must be `on`. They are the policy's `flow_output` and `detail_storage` switches. |
| `FLOWWATCH_EXPORTER_ID` | Random alias of 32 lowercase hex digits. Do not derive it from an address or name. |
| `FLOWWATCH_FLOW_RETENTION` | Retention enforced by the sink, `1m` to `24h`. Older observations are not sent. |
| `FLOWWATCH_FLOW_SOCKET` | Absolute path of the sink's Unix socket. |

With both switches off, the other settings are ignored. With one switch on or any setting missing or invalid, flow output stays disabled, stderr names the setting without its value, and summaries continue.

The socket needs Linux. Other users must have no access to it, and its directory must not be writable by others. The process answering must run as the socket's owner. Each connection checks this again.

## Sink protocol

The collector connects and writes JSON Lines. The sink answers **one newline byte per row, in order, once it has taken responsibility for the row**. Any other answer closes the connection.

Unconfirmed rows are sent again unchanged after a failure, so the sink must drop duplicates by the contract's replay key. A sink that stored a row but could not confirm it will see it twice.

## Limits and losses

| Rule | Value |
| --- | --- |
| Queue | 8,192 rows in memory. When full, new rows are dropped. |
| Time in queue | 50 seconds, or until retention ends if sooner |
| Batch | 256 rows, 2 seconds to be confirmed |
| Retry | After 100 ms, doubling to 5 s |
| Shutdown | 2 seconds to deliver what is queued, the rest is discarded |

Only a separate goroutine touches the sink. The receive loop appends to the queue and never waits for delivery. Nothing is written to disk or replayed after a restart.

While flow output is on, stderr gets one line per window with totals since the start:

| Counter | Meaning |
| --- | --- |
| `waiting`, `queued`, `sent` | Rows in the queue now, accepted into it, and confirmed by the sink |
| `queue_full` | Dropped because the queue was full |
| `expired` | Dropped after their time in the queue |
| `discarded` | Dropped at shutdown |
| `withheld` | Records whose exporter process or template revision is uncertain |
| `outdated` | Records observed before the retention period or more than 5 minutes in the future |
| `unmapped` | Records without any field in the contract |
| `connects` | Connection attempts |

After shutdown, `queued` equals `sent + expired + discarded`. A row can count as lost here although the sink stored it, if its confirmation never arrived.

## Mapping decisions

The contract defines the fields. Where it leaves room:

- **Both address families in one template.** If only one family has nonzero addresses, that one is used. If both do, family and addresses are `unknown`.
- **Repeated fields** count as observed if they agree and are `unknown` if they differ. Values with an impossible size are `unsupported`, as are times in units the contract does not map.
- **End before start** makes both times `unknown`.
- **Sampling from options records** is used only if every scope field matches the record: domain, template, interface or selector. Several matching scopes must agree. Evidence is `unknown` if a scope cannot be compared, if the flow started before the evidence was first exported, or if the options template is no longer current. Up to 64 scopes are kept per stream. If more arrive, sampling is `unknown` for that stream for 90 minutes. Options records are never sent as flows.
- **Sessions** follow the collector's [streams](README.md). An expired, evicted or restarted stream gets a new session ID, and so does one whose only template is withdrawn. After more than 4,096 template IDs in one stream, a new session begins to bound memory.
- **Delayed messages** produce no rows if they could predate the current template revision.
- **Snapshots** are sent when a template is defined or replaced, or when its sampling availability changes. A snapshot lost from the queue is sent again with the template's next data.

## Checks

The tests in the [collector README](README.md#checks) cover this path. To check the wire format, write rows from 5,000 random synthetic messages and pass them to the contract's own checker:

```sh
FLOWWATCH_FLOW_ROWS=/tmp/rows.jsonl go test -count=1 -run WriteFlowRows ./collector
(cd contracts/flow-v1 && go run . /tmp/rows.jsonl)
```

`go test -run '^$' -bench 'Receive|FlowOutput' ./collector` measures overhead. On a shared 4-core 2.6 GHz Xeon VM with 20 records of 11 fields per message, including a template in each:

| Flow output | Records per second |
| --- | --- |
| Off | 1,300,000 |
| On, queue full (sink absent) | 860,000–1,150,000 |
| On, mapping only | 390,000–420,000 |
| On, confirmed by an in-memory sink that stores nothing | 125,000–145,000 |

These are loop timings, not UDP capacity. The last row is a ceiling for delivery. Above it, or above what the real sink can store, rows are dropped and counted.

Not tested: a real gateway, a real storage service, and a sink in another container.
