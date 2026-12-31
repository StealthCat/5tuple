# Collector

Receives IPFIX from one configured exporter and prints [summary v1](../docs/summary-v1.md) rows. This page covers how it keeps templates. IPFIX data cannot be read without the template that describes it, so this state decides whether counts are right.

## Template state

Templates belong to one stream, a source port plus an observation domain. The same ID in another stream is unrelated.

| Limit | Value | At the limit |
| --- | --- | --- |
| Streams | 64 | The least recently active stream is dropped. |
| Templates per stream | 128 | The least recently used template is dropped. |
| Fields per template | 512 | The template is refused. |
| Lifetime | 30 minutes since the template was last received | The template is dropped, even if data still uses it. |

- A template is also refused if it has no fields, or more than four fields per byte of the smallest record. The decoder allocates every field of every record, so such a template turns a small datagram into gigabytes.
- A refused template still removes the earlier definition of its ID, and still counts in `templates`.
- Data without a usable template counts in `missing_template`. It is never decoded with a guess or held for later.
- An `invalid` datagram changes no template state.
- Datagrams that leave a stream without templates use no stream slot.

An exporter that sends templates less often than every 30 minutes will show periodic `missing_template` counts. Raise `templateLifetime` in `templates.go` if a gateway does that.

## Exporter restart

After a restart, an exporter may reuse a port and give old IDs new meanings. The collector drops a stream's templates when its sequence number falls back to below 4096, unless the drop looks like UDP reordering: at most 4096 records, with an export time no newer and at most 60 seconds older.

These restarts are not detected, and old templates stay in use until replaced or expired:

- the exporter resumes at a sequence number of 4096 or more, or always sends the same one
- it had sent at most 4096 records and restarts within the same export second

## Checks

```sh
go vet ./...
go test -race -count=1 ./...
go test -run '^$' -fuzz FuzzReceive -fuzztime 40s -fuzzminimizetime 10x ./collector
```

`TestStress` fills every slot with the largest templates and logs memory use.

To repeat the stress run against the container on a disposable Linux host, use loopback only:

```sh
export FLOWWATCH_BIND=127.0.0.1 FLOWWATCH_EXPORTER=127.0.0.2 FLOWWATCH_INTERVAL=2s
docker compose -p flowwatch-stress up -d --build collector
FLOWWATCH_TEST_TARGET=127.0.0.1:2055 go test -count=1 -run TestSend -v ./collector
sleep 3
docker compose -p flowwatch-stress ps -a
docker compose -p flowwatch-stress logs --no-log-prefix collector
docker compose -p flowwatch-stress down
```

The container must still be running. The last row with traffic must show 101 datagrams, 1 template, 200 records and 1200 octets, unless a window boundary splits it in two.
