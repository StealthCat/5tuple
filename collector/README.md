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
- **Exporter restart** is inferred per stream when the IPFIX sequence number moves back, or ahead by more than 16,777,216. All templates of that stream are dropped. A datagram exported no later than the previous one, and at most 60 seconds earlier, counts as reordered instead. The same applies when a template-only message has the same sequence number and a slightly older timestamp. Reordered definitions apply within their own message only. They cannot roll back the active layout. For 60 seconds after a detected restart, the collector also ignores announcements exported up to 60 seconds before that restart, even when their sequence number is higher. This guard occupies the existing stream slot.
- **Refused templates** are withdrawals, oversized templates and templates where more than half the fields have zero length. The last kind makes the decoder expand one datagram into hundreds of megabytes. A refused template still retires the definition it replaces.
- **Malformed messages** count as `invalid` and leave template state untouched.

Data without a current template counts under `missing_template` until the exporter sends one. After a restart, a short rise there is expected.

## Limits of restart detection

An exporter that always sends the same sequence number or export time gives no evidence of a restart. Its old templates stay in use until replaced or expired. An exporter that interleaves several sequence counters in one domain and port would look like it restarts repeatedly, seen as persistent `missing_template` counts. Check both during the gateway pilot. Also check for recurring missing-template spikes over multiple refresh cycles. The 90-minute active lifetime and 30-minute idle expiry are pilot defaults pending that evidence.

## Checks

```sh
go vet ./...
go test -race -count=1 ./...
go test -run '^$' -fuzz FuzzReceive -fuzztime 60s ./collector
```

`FLOWWATCH_STRESS=100000 go test -count=1 -v -run TestStress ./collector` runs a longer stress test and reports the peak live heap. To run it under the Compose memory limit on a Linux Docker host:

```sh
CGO_ENABLED=0 go test -c -o /tmp/flowwatch-stress ./collector
docker run --rm --memory 256m --pids-limit 64 --read-only --cap-drop ALL --network none \
  -e FLOWWATCH_STRESS=100000 -v /tmp/flowwatch-stress:/stress:ro alpine /stress -test.v -test.run TestStress
```
