# Collector capacity, 2026-12-31

**The receive buffer limits the pilot collector, not the CPU.** With Linux defaults it began losing datagrams at about half a CPU core. A larger buffer raised the lossless rate about 3.6 times.

**Planning figure:** stay below 5,000 datagrams per second with default settings. That is about half the lowest lossless rate measured here.

These are synthetic loopback results from one virtual machine. They are not a promise for a real gateway or network card.

## Default settings

`net.core.rmem_default` was 212,992 bytes. Each rate was held for 10 seconds without loss.

| Mix | Datagram | Datagrams/s | Records/s | CPU cores | Largest safe burst |
| --- | --- | --- | --- | --- | --- |
| `small`: 1 record | 73 bytes | 42,138 | 42,138 | 0.47 | 2,500 |
| `full`: 25 records | 1,345 bytes | 14,550 | 363,748 | 0.48 | 50 |
| `mixed`: IPv4, IPv6, VLAN, sampling | 1,156 bytes | 15,206 | 273,712 | 0.49 | 50 |
| `many-templates`: 64 templates | 928 bytes | 11,349 | 181,592 | 0.46 | 50 |
| `full`, Docker image with Compose limits | 1,345 bytes | 19,049 | 476,234 | 0.61 | 50 |

The image is probably not faster than the local build. The lossless rate varies between runs because one pause of a few milliseconds is enough to cause a drop. `full` gave 14,550 and 19,049 in these two runs.

## With a 4 MiB receive buffer

| Mix | Datagrams/s | Records/s | CPU cores | Largest safe burst |
| --- | --- | --- | --- | --- |
| `full` | 51,734 | 1,293,354 | 1.33 | 1,000 |
| `mixed` | 55,284 | 995,108 | 1.17 | 1,000 |

At this point CPU is the limit: `full` peaks at about 53,000 datagrams per second however fast they arrive.

## Other measurements

- **Accuracy:** all 181 trials were fully accounted for. Nothing received was miscounted, even under overload.
- **Recovery:** after overload, the queue emptied within 3 ms (25 ms with the large buffer). No datagrams were dropped after that in any trial.
- **Memory:** peak RSS was 20 MiB, against the 256 MiB Compose limit.
- **Queue delay at the lossless rate:** mean 0.1 ms or less and peak about 5 ms with default settings. With the large buffer and `full` at its limit, mean 6 ms and peak 25 ms.
- **Summary rows** arrived within 4 ms of the end of their window.
- **Generator:** it could send 590,000 to 700,000 datagrams per second to an unread socket, well above the collector's limit for large datagrams. In the `small` overload it reached only 175,000 per second, so the ceiling for `small` is not established.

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
| More than 25,000 datagrams/s sustained, or CPU above 0.7 cores | Move to faster cores and rerun this benchmark there. The collector reads from one socket in one loop, so extra cores help little. |

`sysctl -w net.core.rmem_default=4194304` enlarges the buffer, but for every new socket on the host.

**Suggestion for the collector owner:** call `SetReadBuffer` on the socket instead, which affects only the collector. Linux caps that at `net.core.rmem_max`. This was not tested.

## Environment

- Benchmark and collector at `207c581`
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
