# Collector benchmark results

Synthetic traffic on one virtual machine. A real gateway has not been measured (#7), and other hardware will differ.

## Summary

- **Sustained load:** no loss at up to 15,000 full datagrams a second, about 500,000 records a second, in three runs of 5 seconds each. At 20,000 a second, two of the three runs lost about 0.03%. Plan for at most 10,000 a second on a host like this.
- **Bursts are the weak point.** With the default 212,992-byte receive buffer, only about 92 full datagrams fit. A burst of 500 lost about two thirds or more, even though the average load was tiny.
- **A larger buffer fixes short bursts.** With 4 MiB, the same burst lost nothing. It does not help when the load stays above what the collector can decode.
- **Recovery:** the queue emptied within 3 ms at the default buffer and 37 ms at 4 MiB. The next second of traffic lost nothing after every burst.
- **Memory:** at most 16 MiB of the 256 MiB limit.

## When to scale up

Summary v1 does not report kernel drops, so check them on the collector host. The last column is the number dropped since the collector started:

```sh
awk 'NR==1 || $2 ~ /:0807$/' /proc/net/udp
```

| Sign | What to do |
|---|---|
| Drops grow while the collector uses little CPU | Bursts overflow the buffer. Raise it as shown below. |
| Collector CPU stays above 50% of a core | It is past the 10,000 a second advised here. Move to a faster host or reduce what the gateway exports. |
| Drops grow with CPU near or above 100% | It is out of capacity. A larger buffer only delays the loss. |

To raise the buffer on the collector host, then restart the collector:

```sh
sudo sysctl -w net.core.rmem_default=4194304
```

This is a host-wide default for new sockets and resets on reboot. The collector does not set its own buffer size. Doing that would avoid the host setting, and is worth a follow-up in `collector/`.

## Environment

| | |
|---|---|
| Processor | Intel(R) Xeon(R) Processor @ 2.30GHz, 4 CPUs |
| Memory | 16473216 kB |
| Kernel | 6.18.44-fc-v5796 |
| Go | go1.27.5 |
| Commit | e3f8945 |
| Collector | Compose service, Docker 29.10.2, Compose 5.8.1 |
| Receive buffer | 212992 bytes (net.core.rmem_default) |
| Steady step | 2 s |

The commit is the collector that was measured. The loopback generator ran on the same 4 CPUs.

## Repeated steady runs

`go run ./bench/collector -compose -mixes full -rates 5000,10000,15000,20000 -seconds 5 -bursts 80`, three times:

| Offered /s | Drops, run 1 | Drops, run 2 | Drops, run 3 | CPU % | Peak queue |
|---|---|---|---|---|---|
| 5000 | 0 | 0 | 0 | 24–26 | 25 |
| 10000 | 0 | 0 | 0 | 41–42 | 56 |
| 15000 | 0 | 0 | 0 | 53 | 70 |
| 20000 | 0 of 100000 | 34 of 100000 | 29 of 99948 | 64–69 | 92 |

The generator missed its rate by at most 0.05% in these runs.

## Default receive buffer

`go run ./bench/collector -compose`

### Mix: full

datagrams filled with IPv4, IPv6 and VLAN records, templates once per 1000

Average datagram: 1380 bytes, 33.1 records. The kernel charges about 2304 bytes of buffer for each.

| Offered /s | Sent /s | Records /s | Sent | Decoded | Kernel drops | CPU % | CPU µs per datagram | Mean queue wait | Peak queue |
|---|---|---|---|---|---|---|---|---|---|
| 5000 | 5000 | 165350 | 10000 | 10000 | 0 | 25 | 50.0 | 7 µs | 11 |
| 20000 | 20000 | 661400 | 40000 | 40000 | 0 | 65 | 32.8 | 26 µs | 59 |
| 40000 | 40000 | 1318144 | 80000 | 79717 | 283 (0.4%) | 114 | 28.7 | 222 µs | 92 |
| 80000 | 79779 | 1822593 | 159559 | 110303 | 49256 (30.9%) | 136 | 24.7 | 1.2 ms | 92 |

| Burst | Sent /s | Decoded | Kernel drops | Drained after | Lost in the next second at 1000/s |
|---|---|---|---|---|---|
| 50 | 189814 | 50 | 0 | 740 µs | 0 |
| 100 | 95007 | 92 | 8 (8.0%) | 1.8 ms | 0 |
| 500 | 283711 | 159 | 341 (68.2%) | 1.8 ms | 0 |
| 5000 | 364450 | 780 | 4220 (84.4%) | 1.1 ms | 0 |

Peak resident memory: 15.7 MiB. Slowest row: read 1.6 ms after its window ended.

### Mix: single

one IPv4 record per datagram, templates once per 1000

Average datagram: 57 bytes, 1.0 records. The kernel charges about 832 bytes of buffer for each.

| Offered /s | Sent /s | Records /s | Sent | Decoded | Kernel drops | CPU % | CPU µs per datagram | Mean queue wait | Peak queue |
|---|---|---|---|---|---|---|---|---|---|
| 5000 | 5000 | 4995 | 10000 | 10000 | 0 | 15 | 30.0 | 10 µs | 14 |
| 20000 | 20000 | 19980 | 40000 | 40000 | 0 | 35 | 17.5 | 20 µs | 66 |
| 40000 | 40000 | 39960 | 80000 | 80000 | 0 | 46 | 11.5 | 17 µs | 68 |
| 80000 | 79838 | 79759 | 159677 | 159677 | 0 | 54 | 6.8 | 16 µs | 90 |

| Burst | Sent /s | Decoded | Kernel drops | Drained after | Lost in the next second at 1000/s |
|---|---|---|---|---|---|
| 50 | 159125 | 50 | 0 | 76 µs | 0 |
| 100 | 265533 | 100 | 0 | 96 µs | 0 |
| 500 | 488109 | 256 | 244 (48.8%) | 1.8 ms | 0 |
| 5000 | 343916 | 4332 | 668 (13.4%) | 78 µs | 0 |

Peak resident memory: 9.1 MiB. Slowest row: read 2.2 ms after its window ended.

### Mix: templates

8 templates of 20 fields and 10 records in every datagram

Average datagram: 1021 bytes, 10.0 records. The kernel charges about 2304 bytes of buffer for each.

| Offered /s | Sent /s | Records /s | Sent | Decoded | Kernel drops | CPU % | CPU µs per datagram | Mean queue wait | Peak queue |
|---|---|---|---|---|---|---|---|---|---|
| 5000 | 5000 | 49950 | 10000 | 10000 | 0 | 22 | 44.0 | 11 µs | 14 |
| 20000 | 20000 | 199790 | 40000 | 39998 | 2 (0.0%) | 62 | 31.0 | 31 µs | 72 |
| 40000 | 40000 | 398215 | 80000 | 79723 | 277 (0.3%) | 91 | 22.8 | 64 µs | 91 |
| 80000 | 79905 | 691319 | 159810 | 138424 | 21386 (13.4%) | 130 | 18.8 | 684 µs | 92 |

| Burst | Sent /s | Decoded | Kernel drops | Drained after | Lost in the next second at 1000/s |
|---|---|---|---|---|---|
| 50 | 143873 | 50 | 0 | 705 µs | 0 |
| 100 | 159352 | 100 | 0 | 1.6 ms | 0 |
| 500 | 478601 | 164 | 336 (67.2%) | 1.7 ms | 0 |
| 5000 | 378891 | 765 | 4235 (84.7%) | 1.3 ms | 0 |

Peak resident memory: 13.4 MiB. Slowest row: read 3.9 ms after its window ended.

## 4 MiB receive buffer

`sysctl -w net.core.rmem_default=4194304`, then `go run ./bench/collector -compose -mixes full,single`

### Mix: full

datagrams filled with IPv4, IPv6 and VLAN records, templates once per 1000

Average datagram: 1380 bytes, 33.1 records. The kernel charges about 2304 bytes of buffer for each.

| Offered /s | Sent /s | Records /s | Sent | Decoded | Kernel drops | CPU % | CPU µs per datagram | Mean queue wait | Peak queue |
|---|---|---|---|---|---|---|---|---|---|
| 5000 | 5000 | 165350 | 10000 | 10000 | 0 | 26 | 52.0 | 9 µs | 6 |
| 20000 | 20000 | 661400 | 40000 | 40000 | 0 | 63 | 31.8 | 46 µs | 91 |
| 40000 | 39973 | 1321892 | 79946 | 79946 | 0 | 106 | 26.6 | 158 µs | 127 |
| 80000 | 79473 | 1790074 | 158946 | 108319 | 50627 (31.9%) | 138 | 25.6 | 26.3 ms | 1697 |

| Burst | Sent /s | Decoded | Kernel drops | Drained after | Lost in the next second at 1000/s |
|---|---|---|---|---|---|
| 50 | 183305 | 50 | 0 | 1.5 ms | 0 |
| 100 | 215002 | 100 | 0 | 1.3 ms | 0 |
| 500 | 183634 | 500 | 0 | 9.7 ms | 0 |
| 5000 | 260967 | 2609 | 2391 (47.8%) | 36.8 ms | 0 |

Peak resident memory: 14.1 MiB. Slowest row: read 4.2 ms after its window ended.

### Mix: single

one IPv4 record per datagram, templates once per 1000

Average datagram: 57 bytes, 1.0 records. The kernel charges about 832 bytes of buffer for each.

| Offered /s | Sent /s | Records /s | Sent | Decoded | Kernel drops | CPU % | CPU µs per datagram | Mean queue wait | Peak queue |
|---|---|---|---|---|---|---|---|---|---|
| 5000 | 5000 | 4995 | 10000 | 10000 | 0 | 15 | 30.0 | 6 µs | 15 |
| 20000 | 20000 | 19980 | 40000 | 40000 | 0 | 33 | 16.8 | 23 µs | 45 |
| 40000 | 40000 | 39960 | 80000 | 80000 | 0 | 46 | 11.5 | 20 µs | 120 |
| 80000 | 79798 | 79718 | 159597 | 159597 | 0 | 54 | 6.8 | 24 µs | 205 |

| Burst | Sent /s | Decoded | Kernel drops | Drained after | Lost in the next second at 1000/s |
|---|---|---|---|---|---|
| 50 | 184911 | 50 | 0 | 61 µs | 0 |
| 100 | 257911 | 100 | 0 | 51 µs | 0 |
| 500 | 259131 | 500 | 0 | 62 µs | 0 |
| 5000 | 181493 | 5000 | 0 | 102 µs | 0 |

Peak resident memory: 9.0 MiB. Slowest row: read 4.2 ms after its window ended.

## Not tested

- A real gateway, a real network card or a sender on another host.
- Runs longer than 5 seconds a step, several source ports, or an idle host with fewer CPUs.
- Raising the buffer from inside the collector.
