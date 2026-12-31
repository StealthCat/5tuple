# Collector template state

IPFIX data cannot be read without the template that describes it. The collector keeps templates in memory, keyed by UDP source port, observation domain and template ID. Summary v1 is unchanged.

Detailed records can be sent to a private sink, see [optional flow output](FLOW_OUTPUT.md). That is off by default.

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
- **Refused templates** are withdrawals, oversized templates and templates where more than half the fields have zero length. The last kind makes the decoder expand one datagram into hundreds of megabytes. A refused template still retires the definition it replaces.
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
- A template set must be one or more whole template records, then at most zero padding shorter than a template with one field: 7 bytes, or 9 for options templates. Template IDs below 256, and options templates whose scope count is zero or above the field count, are malformed. More zero padding than allowed reads as template ID 0, so it is refused too.
- Anything else makes the whole message `invalid`. None of its records, templates or restart evidence is kept, including sets before the bad one.
- A set without a known template cannot be checked. The message counts in `missing_template`, unless another set proves it `invalid`.

An exporter that pads with nonzero bytes breaks RFC 7011 and shows up as `invalid`, because its padding cannot be told from a truncated record. Records cut to a length that still reads as whole records plus zero padding cannot be detected.

## Checks

```sh
go vet ./...
go test -race -count=1 ./...
go test -run '^$' -fuzz FuzzReceive -fuzztime 60s ./collector
go test -run '^$' -bench Receive ./collector
```

`FLOWWATCH_STRESS=100000 go test -count=1 -v -run TestStress ./collector` runs a longer stress test and reports the peak live heap. To run it under the Compose memory limit on a Linux Docker host:

```sh
CGO_ENABLED=0 go test -c -o /tmp/flowwatch-stress ./collector
docker run --rm --memory 256m --pids-limit 64 --read-only --cap-drop ALL --network none \
  -e FLOWWATCH_STRESS=100000 -v /tmp/flowwatch-stress:/stress:ro alpine /stress -test.v -test.run TestStress
```
