# Blockinator DNS history

Defines how DNS decision history looks when it is read from Blockinator. **No real source is connected.** Blockinator 1.20.32 has no supported read-only way to read its history, so the only source here is `Mock`, which holds made-up rows in memory. This package opens no connection, file or database.

Not used, on purpose:

- **The administrator's query page.** It needs a full administrator session.
- **The decision API.** Every decision it makes writes a row to the history.
- **The database.** It holds more than this feature may see.

A real source needs its own approval first. See the [privacy policy](../../docs/architecture/privacy.md).

## A query

One client address and at most one hour. The newest 500 rows are returned, oldest first.

| Result | Meaning |
|---|---|
| `Truncated` | More rows matched than were returned |
| `Gap` | The oldest row in the history is newer than the start of the window, or the history is empty |

Blockinator removes its oldest rows by count, for all clients together. That is why the gap is judged on the whole history. Record types that Blockinator is told to ignore are never stored, and the history cannot show that.

## Supported fields

| Field | Use |
|---|---|
| `id`, `ts` | Order and time. A time without an offset is UTC |
| `client_ip` | The address that asked. It can belong to a forwarder that asks for many devices |
| `server_id` | Which DNS server asked for the decision |
| `qname`, `qtype`, `qclass` | The question. Only class `IN` is accepted |
| `blocked`, `reason`, `matched_list_type` | The decision: allowed, blocked or allowed by a whitelist |
| `answers` | **Not stored by Blockinator.** Only invented fixtures have it |

Other columns, such as the client's name, its port, list names and the raw request, are refused. One row that cannot be read refuses the whole history, because leaving it out could make an unclear result look certain.

## Checks

```sh
go test -race -count=1 ./integrations/blockinator ./features/dns
```

`testdata/rows.json` holds four made-up rows, written with the storage code of Blockinator 1.20.32 (`339017f`) to a temporary SQLite file. MySQL and a running Blockinator were not tested.
