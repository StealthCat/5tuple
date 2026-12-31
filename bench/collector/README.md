# Collector benchmark

Finds how much synthetic IPFIX the collector can take before Linux drops datagrams. Traffic stays on loopback, from `127.0.0.2` to `127.0.0.1:2055`. Measured figures are in [RESULTS.md](RESULTS.md).

## Run it

Use an otherwise idle, disposable Linux host with Go 1.23 or later and UDP port 2055 free. Run from the repository root:

```bash
go run ./bench/collector -report bench.json
```

This takes about 3.5 minutes. Trials run one at a time because parallel runs would compete for CPU.

- `-quick` takes about a minute. Use it to check the tool, not for capacity figures.
- `-mix full` runs one traffic mix: `small`, `full`, `mixed` or `many-templates`.
- `-image NAME` tests a local Docker image under the limits in `compose.yaml`.

It exits 1 if totals do not add up, if recovery is not shown (drops or send errors after the queue has emptied), or if no lossless rate is found. Losses under overload are expected and do not fail the run.

## How it works

Every trial starts a fresh collector with one-second windows.

1. **Overload:** send flat out, then check that a light load gets through without loss.
2. **Search and soak:** narrow down the highest rate without loss, then hold it for 10 seconds. If anything is lost, back off 15% and try again.
3. **Half:** repeat at half that rate.
4. **Bursts:** send 50 to 10,000 datagrams at once, five times per size. Every repeat must be lossless.

| Figure | Source |
| --- | --- |
| Sent | The generator's own count |
| Received, decoded | The collector's summary rows |
| Kernel drops | The socket's `drops` column in `/proc/net/udp` |
| CPU, peak RSS | `/proc/PID` of the collector |
| Queue delay | Estimated from queue length, sampled every 2 ms, and the rate served |
| Drain | Time from the last datagram sent until the queue is empty |

**`accounted` does not trust the collector's own totals.** The number of template and data messages is worked out from separate counters and compared with what the generator sent. Any shortfall must equal the kernel's drops. Without drops, every counter must match the traffic exactly.

**Generator limits are kept apart.** The tool first measures how fast the generator sends to a socket nobody reads. During paced runs, a generator that stalls slows down instead of sending a catch-up burst. A run below 98% of its target rate is marked `generator_limited` and never counts as lossless. Reports show the target and the rate actually sent separately.
