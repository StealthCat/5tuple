# Collector capacity, 2026-12-31

**The receive buffer limits the pilot collector, not the CPU.** With Linux defaults it began losing datagrams at about half a CPU core. A 4 MiB buffer raised the lossless rate about 2.5 times.

**Planning figure:** stay below 5,000 datagrams per second with default settings. That is less than half the lowest lossless rate measured here.

These are synthetic loopback results from one shared virtual machine. They are not a promise for a real gateway or network card.

Rates are what was actually sent, averaged over about 10 seconds without loss. Records are ordinary flow records only, without templates or options.

## Default settings

`net.core.rmem_default` was 212,992 bytes.

| Mix | Datagram | Target datagrams/s | Sent datagrams/s | Sent records/s | CPU cores | Largest safe burst |
| --- | --- | --- | --- | --- | --- | --- |
| `small`: 1 record | 73 bytes | 45,158 | 45,156 | 45,111 | 0.47 | 2,500 |
| `full`: 25 records | 1,345 bytes | 13,441 | 13,429 | 335,386 | 0.42 | 50 |
| `mixed`: IPv4, IPv6, VLAN, sampling | 1,156 bytes | 19,283 | 19,274 | 346,593 | 0.59 | 50 |
| `many-templates`: 64 templates | 928 bytes | 15,359 | 15,353 | 244,673 | 0.53 | 50 |
| `full`, Docker image with Compose limits | 1,345 bytes | 20,675 | 20,674 | 516,342 | 0.66 | 50 |

## With a 4 MiB receive buffer

| Mix | Target datagrams/s | Sent datagrams/s | Sent records/s | CPU cores | Largest safe burst |
| --- | --- | --- | --- | --- | --- |
| `full` | 33,965 | 33,829 | 844,887 | 1.10 | 1,000 |
| `mixed` | 45,763 | 45,452 | 817,311 | 1.17 | 1,000 |

Here CPU is the limit. Under overload the collector took in about 42,000 `full` datagrams per second however fast they arrived.

## How much the figures vary

One pause of a few milliseconds is enough to cause a drop, so lossless rates differ from run to run. Treat them as rough:

- The image is probably not faster than the local build. Both ran the same code on `full`, giving 20,674 and 13,429.
- An earlier run at `207c581`, before the decoder changes in #65, gave 14,540 for `full` by default and 51,717 with the 4 MiB buffer. The generator was also slower in the later large-buffer run, so the host probably explains part of the difference. This benchmark does not separate that from the cost of #65.

## Other measurements

- **Accuracy:** in all 187 trials the collector's counters matched what was sent, less kernel drops, even under overload.
- **Recovery:** after overload, the queue emptied within 2 ms by default and 37 ms with the large buffer. The light load that followed was sent without errors and lost nothing.
- **Memory:** peak RSS was 18 MiB, against the 256 MiB Compose limit.
- **Queue delay at the lossless rate:** mean 0.1 ms or less and peak 4 ms by default. With the large buffer, mean up to 1.5 ms and peak 25 ms.
- **Summary rows** arrived within 6 ms of the end of their window.
- **Generator:** it could send 540,000 to 710,000 datagrams per second to an unread socket, well above the collector's limit for large datagrams. In the `small` overload it reached only 161,000 per second and almost nothing was dropped, so the ceiling for `small` is not established.

## Why it drops

The default buffer holds about 93 large datagrams. At 15,000 per second that is 6 ms of traffic, so a short scheduling pause can overflow it. Bursts of 100 can be lost even when the average rate is low.

**Losses do not appear in summary v1**, because the collector never sees those datagrams. To check on the collector host, read the last column (`drops`):

```bash
grep -E ':0807 ' /proc/net/udp
```

## When to scale up

| Sign | Action |
| --- | --- |
| `drops` rises at all | Enlarge the receive buffer |
| More than 5,000 datagrams/s sustained | Enlarge the buffer before relying on the counts |
| More than 15,000 datagrams/s sustained, or CPU above 0.7 cores | Move to faster cores and rerun this benchmark there. The collector reads from one socket in one loop, so extra cores help little. |

`sysctl -w net.core.rmem_default=4194304` enlarges the buffer, but for every new socket on the host. Setting it in the collector is left for a separate comparison against this baseline.

## Environment

- Benchmark and collector at `37a5848`, which includes the record validation from #65
- 4 virtual CPUs, Intel Xeon at 2.10 GHz, 16 GB memory
- Linux 6.18.44, Go 1.27.5, Docker Engine 29.10.2

## Reproduce

```bash
go run ./bench/collector -report bench.json
```

For the image row:

```bash
docker build -t flowwatch-bench .
```

```bash
go run ./bench/collector -mix full -image flowwatch-bench
```

This sandbox needs a proxy, so its image was built with a proxy CA added to the build stage. The Dockerfile was unchanged. For the 4 MiB rows, set the `sysctl` above on a disposable host, run with `-mix full` and then `-mix mixed`, and restore the old value.

## Not tested

- Real gateways, network cards, packet loss before the host, or several exporters
- Runs longer than 10 seconds at one rate, or 60-second windows
- Decode time for a single datagram, which the collector does not expose
- The image with a larger buffer
- Hosts with other CPU types, or with competing load
