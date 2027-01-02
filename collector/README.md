# Collector template state

IPFIX data cannot be read without the template that describes it. The collector keeps templates in memory, keyed by UDP source port, observation domain and template ID. Summary v1 is unchanged.

| Rule | Value |
| --- | --- |
| Streams (source port and domain pairs) | 32, least recently used evicted first |
| Templates per stream | 256, least recently used evicted first |
| Fields per template | 256, larger templates are refused |
| Template lifetime since last received | 90 minutes, even while data keeps arriving |
| Stream lifetime without a usable message | 30 minutes |

- **Eviction** touches one entry. Only a message with a usable template can create a stream, so data without templates evicts nothing.
- **Exporter restart** is assumed per stream when the IPFIX sequence number falls back by more than 4096 records, or by less if it lands below 4096 with an export time that is newer or more than 60 seconds older. All templates of that stream are dropped, because undecoded data is visible in `missing_template` and data decoded with an obsolete layout is not. Moving forward, wrapping and losing records are not restarts. For 60 seconds after a detected restart, the collector also ignores announcements exported up to 60 seconds before that restart, even when their sequence number is higher. This guard occupies the existing stream slot.
- **Ambiguous messages** meet the restart rule but were exported no later than the newest message seen, and at most 60 seconds earlier. They may be delayed rather than restarted. The stream's templates are dropped, and definitions in such messages are not kept either. Data counts in `missing_template` until a newer message brings a definition. A restarted exporter whose clock is behind recovers once its export time has caught up.
- **Reordered messages** are those sent before the newest one seen: a lower sequence number, or the same one with an older export time, with an export time no newer and at most 60 seconds older. Their definitions apply within their own message only. They cannot roll back the active layout.
- **Template withdrawals** over UDP are ignored (RFC 7011 section 8.4): they count in `templates`, but retire, refresh or create nothing and do not advance revisions. **Refused templates** are oversized templates and templates where more than half the fields have zero length. The last kind makes the decoder expand one datagram into hundreds of megabytes. A refused template still retires the definition it replaces.
- **Malformed messages** count as `invalid` and leave template state untouched.

Data without a current template counts under `missing_template` until the exporter sends one. After a restart, a short rise there is expected.

## Limits of restart detection

Old templates stay in use until replaced or expired when a restarted exporter:

- always sends the same sequence number
- is first heard at a sequence number above the last one seen, or at 4096 or more and at most 4096 below it
- had sent at most 4096 records and restarts within the same export second

An exporter that interleaves widely separated sequence counters in one domain and port looks like it restarts repeatedly. Its data then counts in `missing_template` until each new announcement. A datagram delayed by more than 4096 records has the same effect once.

During the gateway pilot, check the sequence numbers and look for recurring missing-template spikes over multiple refresh cycles. The 90-minute active lifetime and 30-minute idle expiry are pilot defaults pending that evidence.

## Record boundaries

GoFlow2 v2.2.7 fills a record that runs past the end of its set with whatever bytes are left, and can read padding as another record. The collector therefore finds the whole records in each set first and passes only those bytes to the decoder. Valid records are decoded exactly as before.

- A data set must be one or more whole records, then at most zero padding shorter than the shortest possible record. A variable-length field counts as one byte there.
- A template set must be one or more whole template records, then at most zero padding shorter than a template with one field: 7 bytes, or 9 for options templates. A withdrawal is a four-byte record with field count 0 (ID 2 in set 2 or ID 3 in set 3, or any ID of 256 or more) and is ignored as above; any other template ID below 256, and options templates whose scope count is zero or above the field count, are malformed. More zero padding than allowed reads as template ID 0, so it is refused too.
- Anything else makes the whole message `invalid`. None of its records, templates or restart evidence is kept, including sets before the bad one.
- A set without a known template cannot be checked. The message counts in `missing_template`, unless another set proves it `invalid`.

An exporter that pads with nonzero bytes breaks RFC 7011 and shows up as `invalid`, because its padding cannot be told from a truncated record. Records cut to a length that still reads as whole records plus zero padding cannot be detected.

## Optional flow records

Off by default. Summary v1 on stdout is the only output, and it is the same whether this is on, off or failing.

When enabled, the collector also sends one [flow v1](../contracts/flow-v1/README.md) JSON line per flow record, plus a line whenever a template is installed, replaced or gains sampling evidence. These rows hold addresses, ports and times. Use synthetic traffic until the [privacy policy](../docs/architecture/privacy.md) conditions are met: owner approval, a reviewed field list and a writer that enforces expiry. The collector cannot check those.

| Variable | Value |
| --- | --- |
| `FLOWWATCH_FLOW_OUTPUT` | `on`. Unset or `off` disables |
| `FLOWWATCH_DETAIL_STORAGE` | `on`. Unset or `off` disables |
| `FLOWWATCH_DETAIL_RETENTION` | `1m` to `24h`. Counted from the flow's end, else its start, else the export time. Rows that reach it are not sent, nor are those more than 5 minutes ahead |
| `FLOWWATCH_FLOW_EXPORTER_ID` | 32 random lowercase hex digits. Do not derive it from an address or name |
| `FLOWWATCH_FLOW_SOCKET` | Absolute path of the writer's Unix stream socket |

All five are required. With only some of them the output stays off, stderr names the setting and summaries continue. The socket must give other users no access, and its directory must not be writable by them. Symbolic links and network addresses are refused. The receiver is the optional [writer](../services/writer/README.md#socket), started with `write -socket`. `compose.yaml` does not set any of this up yet.

### When the sink is slow or missing

The receive loop only copies rows into a queue in memory. It never waits for the sink, and nothing is written to disk.

- **Full:** the queue holds 65,536 rows and takes about 28 MB. New rows are dropped when it is full.
- **Old:** each row has a deadline, 55 seconds after receipt or when its retention ends, whichever is first. No part of a row is handed over after that, even in a write that was already blocked. The queue is cleared of such rows once a second. Both kinds count as `lost_aged`.
- **Retry:** the collector reconnects after 0.1 seconds, doubling to at most 5. A write that makes no progress for 2 seconds closes the connection. Only rows not yet handed over are sent again.
- **Reconnect or lost template rows:** each template is announced again at its next refresh.
- **Stop:** queued rows are discarded at once and nothing is replayed, because stopping is also how detail is turned off. A write that waits for the writer ends at once. The last log line counts rows the socket took as `sent` and the others as `lost_shutdown`. A row in `sent` may still not have been read or stored.

A row counts as sent once the socket accepts it. If the writer dies before reading it, the row is lost and not counted as lost. A writer must ignore an unfinished last line.

Every interval, stderr gets one line of totals since start, without row contents: `queued`, `produced`, `sent`, `lost_full`, `lost_aged`, `lost_shutdown`, `skipped_unmapped` (no field flow v1 knows), `skipped_uncertain` (a delayed record that may predate its template), `skipped_time`, `write_failures` and `connect_failures`. `produced` always equals sent plus lost plus queued.

### What the receiver must do

1. Run as its own user, in a group shared with the collector (65532 in the image).
2. Own the socket's directory, mode `0750`. The collector's container can mount it read-only.
3. Set the umask before creating the socket, so that it starts as `0660`. Remove a socket left by a crash first.
4. Accept a new connection after each one ends, and ignore an unfinished last line.
5. Count the 60-second memory limit from `received_utc`, not from arrival. The collector may already have held the row for most of it.
6. Check retention again. A row can expire in the socket's buffer after the collector has handed it over.

### Container check

`TestContainer` runs the built image with the user, read-only root, dropped capabilities, `no-new-privileges`, 256 MB and 64-process limits of `compose.yaml`. A synthetic exporter shares the collector's loopback. A synthetic receiver runs as another user and shares only the socket's directory. No container has any other network. It needs Docker and root, takes about 15 seconds and is skipped unless an image is named:

```sh
docker build -t flowwatch-check .
sudo env CGO_ENABLED=0 FLOWWATCH_IMAGE=flowwatch-check go test -count=1 -v -run TestContainer ./collector
```

Repeated runs on 2026-12-31 with Docker 29.10.2 on Linux gave the same results, apart from the ranges shown:

| Case | Result |
| --- | --- |
| Default, one switch, no retention | 1,000 records counted each time, no connection to the waiting receiver |
| Normal delivery | 5,000 records and 1 template row arrived once, all valid flow v1. The collector wrote no files |
| Receiver hangs | All 100,000 records counted in summaries. 65,555 rows held, 33,502 dropped as full, 60 to 63 MB of memory |
| Receiver resumes | All 66,499 rows counted as sent had arrived, none twice, over 3 connections with 1 unfinished line |
| Collector stopped while the receiver hangs | Exit within 0.1 s, 9,575 rows discarded and counted |
| Receiver killed while reading slowly | All 6,000 records counted in summaries. Just under 300 rows were counted as sent but never read. None arrived twice |
| Collector stopped just after the receiver hangs (2027-01-01) | Exit within 0.1 s. All 426 rows counted as sent had arrived, 1,075 discarded and counted |
| Collector restarted with rows queued | 1,000 rows discarded, none replayed, new session |
| Socket `0666`, socket `0600` or directory `0700` of another user, directory `0777` | Refused, and rows stayed queued |
| Directory `0750` with socket `0660` | Connected |

The collector's logs held no addresses, exporter ID or socket path in any case.

Not covered: Compose itself, host networking, rootless Docker, user namespaces, SELinux or AppArmor rules, and a real gateway. Deadlines are tested only outside the container.

### Sessions, revisions and sampling

- A session ID lasts as long as the collector remembers a stream. Restart, idle expiry, eviction and the loss of a stream's last template all start a new one, with revisions from 1. An ignored withdrawal does not. So does tracking more than 1,024 template IDs in one stream.
- A delayed message that may come from before an exporter restart produces no rows.
- Sampling from options data is used when every scope field matches the record, the domain or the template. It becomes `unknown` when two scopes disagree, the options template was replaced or expired, the record is delayed, or the flow ended before the values were first seen. Up to 64 scopes are kept per stream.
- Scopes narrower than a template, such as a selector ID, are applied to records but not announced in template rows.
- Records with both IPv4 and IPv6 addresses are resolved only when field 60 names the version and the other pair is all zeros.

### Cost

Synthetic datagrams of 25 records with 13 fields each, on a shared 4-core 2.3 GHz virtual machine. This excludes the kernel and is no capacity figure.

| | Time per datagram | Allocated |
| --- | --- | --- |
| Off | 13 µs | 17.8 kB |
| On, receive path | 17 µs | 17.9 kB |
| On, including delivery to a sink that reads | 36 µs | 18.8 kB |

## Checks

```sh
go vet ./...
go test -race -count=1 ./...
go test -run '^$' -fuzz FuzzReceive -fuzztime 60s ./collector
go test -run '^$' -fuzz FuzzFlowRows -fuzztime 60s ./collector
go test -run '^$' -bench . ./collector
```

`TestRowsMatchContract` passes about 6,000 synthetic rows to the flow v1 checker, which downloads its schema library on first use. `-short` skips it.

`FLOWWATCH_STRESS=100000 go test -count=1 -v -run TestStress ./collector` runs a longer stress test and reports the peak live heap. To run it under the Compose memory limit on a Linux Docker host:

```sh
CGO_ENABLED=0 go test -c -o /tmp/flowwatch-stress ./collector
docker run --rm --memory 256m --pids-limit 64 --read-only --cap-drop ALL --network none \
  -e FLOWWATCH_STRESS=100000 -v /tmp/flowwatch-stress:/stress:ro alpine /stress -test.v -test.run TestStress
```
